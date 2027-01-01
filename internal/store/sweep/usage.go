package sweep

import (
	"cmp"
	"context"
	"maps"
	"net/url"
	"slices"
	"time"

	"go.kenn.io/msgvault/internal/sqliteutil"
	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/store/enrichment/ledger"
)

type ModelUsageReport struct {
	Since  string           `json:"since"`
	Rows   []ModelUsageRow  `json:"rows"`
	Recent []ModelUsageCall `json:"recent"`
}

type ModelUsageRow struct {
	Day          string  `json:"day"`
	Feature      string  `json:"feature"`
	Provider     *string `json:"provider" nullable:"true"`
	Model        *string `json:"model" nullable:"true"`
	Calls        int64   `json:"calls"`
	InputTokens  *int64  `json:"input_tokens" nullable:"true"`
	OutputTokens *int64  `json:"output_tokens" nullable:"true"`
	CostMicroUSD *int64  `json:"cost_micro_usd" nullable:"true"`
	Failures     *int64  `json:"failures" nullable:"true"`
}

type ModelUsageCall struct {
	Time                time.Time `json:"time"`
	Feature             string    `json:"feature"`
	Provider            string    `json:"provider"`
	Model               *string   `json:"model" nullable:"true"`
	Status              string    `json:"status"`
	InputTokens         *int64    `json:"input_tokens" nullable:"true"`
	OutputTokens        *int64    `json:"output_tokens" nullable:"true"`
	CostMicroUSD        *int64    `json:"cost_micro_usd" nullable:"true"`
	LatencyMilliseconds *int64    `json:"latency_milliseconds" nullable:"true"`
	FailureClass        string    `json:"failure_class,omitempty"`
}

const recentLimit = 50

type usageKey struct{ day, feature, provider, model string }
type usageTotals struct {
	calls, input, output, cost, failures int64
	pricedLookup                         bool
}

type usageReport struct {
	groups    map[usageKey]*usageTotals
	remaining map[string]*usageTotals
	recent    []ModelUsageCall
}

func (u *usageReport) group(key usageKey) *usageTotals {
	if u.groups[key] == nil {
		u.groups[key] = &usageTotals{}
	}
	return u.groups[key]
}

func recordedCost(cost int64) *int64 {
	if cost == 0 {
		return nil
	}
	return &cost
}

// ModelUsage reads charges and their attribution at the same instant. Deleting
// a person removes batch history but leaves the day's charge intact.
func (s *Store) ModelUsage(ctx context.Context, sinceDay time.Time) (ModelUsageReport, error) {
	sinceDay = sinceDay.UTC().Truncate(24 * time.Hour)
	since := sinceDay.Format(time.DateOnly)
	u := usageReport{groups: make(map[usageKey]*usageTotals), remaining: make(map[string]*usageTotals), recent: []ModelUsageCall{}}
	pg := s.db.IsPostgreSQL()
	err := s.db.ReadSnapshot(ctx, func(q dbcore.Querier) error {
		if err := u.days(ctx, q, since); err != nil {
			return err
		}
		batches := batchUsageSQL + dbcore.TimeKey(pg, "b.created_at") + " DESC, b.attempt_id, b.batch_ordinal DESC, b.call_ordinal DESC"
		if err := u.models(ctx, q, batches, s.owner.TimestampParam(sinceDay), since); err != nil {
			return err
		}
		promises := commitmentUsageSQL + dbcore.TimeKey(pg, "c.created_at") + " DESC, c.id DESC"
		if err := u.models(ctx, q, promises, since); err != nil {
			return err
		}
		if err := u.lookupDays(ctx, q, since); err != nil {
			return err
		}
		return u.lookups(ctx, q, pg, sinceDay)
	})
	if err != nil {
		return ModelUsageReport{}, err
	}
	return u.report(since), nil
}

func (u *usageReport) report(since string) ModelUsageReport {
	for day, v := range u.remaining {
		if v.calls > 0 {
			u.groups[usageKey{day: day, feature: "not_recorded"}] = v
		}
	}
	rows := make([]ModelUsageRow, 0, len(u.groups))
	keys := slices.SortedFunc(maps.Keys(u.groups), func(a, b usageKey) int {
		return cmp.Or(cmp.Compare(b.day, a.day), cmp.Compare(a.feature, b.feature),
			cmp.Compare(a.provider, b.provider), cmp.Compare(a.model, b.model))
	})
	for _, k := range keys {
		v := u.groups[k]
		row := ModelUsageRow{Day: k.day, Feature: k.feature, Calls: v.calls}
		if v.cost != 0 || v.pricedLookup {
			row.CostMicroUSD = &v.cost
		}
		if k.feature != "not_recorded" {
			row.Provider = &k.provider
			row.Failures = &v.failures
		}
		if k.feature != "web_lookups" {
			row.InputTokens = &v.input
			row.OutputTokens = &v.output
		}
		if k.model != "" {
			row.Model = &k.model
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(u.recent, func(a, b ModelUsageCall) int { return b.Time.Compare(a.Time) })
	return ModelUsageReport{Since: since, Rows: rows, Recent: u.recent[:min(len(u.recent), recentLimit)]}
}

func (u *usageReport) days(ctx context.Context, q dbcore.Querier, since string) error {
	rows, err := q.QueryContext(ctx, `SELECT utc_day, actual_requests, actual_input_tokens, actual_output_tokens, actual_cost_micro_usd
		FROM person_sweep_daily_usage WHERE utc_day >= ?`, since)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var day string
		var v usageTotals
		if err := rows.Scan(&day, &v.calls, &v.input, &v.output, &v.cost); err != nil {
			return err
		}
		u.remaining[day] = &v
	}
	return rows.Err()
}

const profileColumns = `COALESCE(p.policy_json ->> 'supplier_label', ''), COALESCE(p.endpoint, ''),
		COALESCE(p.provider_kind, ''), COALESCE(p.model, '')`

const batchUsageSQL = `SELECT b.utc_day, b.created_at,
		CASE WHEN b.purpose IN ('brief', 'brief_repair') THEN 'briefs' ELSE 'profile_details' END,
		b.status, b.failure_class, b.actual_input_tokens, b.actual_output_tokens, b.actual_cost_micro_usd, b.latency_milliseconds,
		` + profileColumns + `
		FROM person_sweep_runs r JOIN person_sweep_attempts a ON a.run_id = r.id
		JOIN person_sweep_batches b ON b.attempt_id = a.id
		LEFT JOIN person_inference_profiles p ON p.fingerprint = r.provider_fingerprint
		WHERE r.started_at >= ? AND b.utc_day >= ? AND b.status IN ('succeeded', 'failed') ORDER BY `

const commitmentUsageSQL = `SELECT c.utc_day, c.created_at, 'promises',
		CASE WHEN c.failure_class = '' THEN 'succeeded' ELSE 'failed' END,
		c.failure_class, c.input_tokens, c.output_tokens, c.cost_micro_usd, c.latency_milliseconds,
		` + profileColumns + `
		FROM person_sweep_commitment_calls c
		LEFT JOIN person_inference_profiles p ON p.fingerprint = c.provider_fingerprint
		WHERE c.utc_day >= ? ORDER BY `

func providerName(label, endpoint, protocol string) string {
	if label != "" {
		return label
	}
	if parsed, err := url.Parse(endpoint); err == nil && parsed.Hostname() != "" {
		return parsed.Hostname()
	}
	return cmp.Or(protocol, "Unknown provider")
}

func (u *usageReport) models(ctx context.Context, q dbcore.Querier, query string, args ...any) error {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	// Each source is newest first. Only its first 50 can make the merged list.
	for i := 0; rows.Next(); i++ {
		var at sqliteutil.RequiredTimestamp
		var day, label, endpoint, protocol, model string
		var input, output, cost, latency int64
		var call ModelUsageCall
		if err := rows.Scan(&day, &at, &call.Feature, &call.Status, &call.FailureClass,
			&input, &output, &cost, &latency, &label, &endpoint, &protocol, &model); err != nil {
			return err
		}
		call.Provider = providerName(label, endpoint, protocol)
		v := u.group(usageKey{day, call.Feature, call.Provider, model})
		v.calls++
		v.input += input
		v.output += output
		v.cost += cost
		if call.Status == "failed" {
			v.failures++
		} else {
			call.FailureClass = ""
		}
		if rest := u.remaining[day]; rest != nil {
			rest.calls--
			rest.input -= input
			rest.output -= output
			rest.cost -= cost
		}
		if i < recentLimit {
			call.Time = at.Time.UTC()
			if model != "" {
				call.Model = &model
			}
			call.InputTokens = &input
			call.OutputTokens = &output
			call.CostMicroUSD = recordedCost(cost)
			if call.Status != "failed" || latency != 0 {
				call.LatencyMilliseconds = &latency
			}
			u.recent = append(u.recent, call)
		}
	}
	return rows.Err()
}

func (u *usageReport) lookupDays(ctx context.Context, q dbcore.Querier, since string) error {
	rows, err := q.QueryContext(ctx, `SELECT d.utc_day, p.provider_name, d.requests_started, d.cost_charged_usd_micros
		FROM person_enrichment_day_counters d JOIN person_enrichment_profiles p ON p.fingerprint = d.profile_fingerprint
		WHERE d.utc_day >= ? AND d.requests_started > 0`, since)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var day, name string
		var calls, cost int64
		if err := rows.Scan(&day, &name, &calls, &cost); err != nil {
			return err
		}
		v := u.group(usageKey{day: day, feature: "web_lookups", provider: name})
		v.calls += calls
		v.cost += cost
	}
	return rows.Err()
}

func (u *usageReport) lookups(ctx context.Context, q dbcore.Querier, pg bool, since time.Time) error {
	key := dbcore.TimeKey(pg, "a.created_at")
	rows, err := q.QueryContext(ctx, `SELECT a.created_at, p.provider_name, a.actual_cost_usd_micros,
		CASE WHEN `+ledger.FailedAttemptSQL+` THEN 'failed' WHEN state = 'succeeded' THEN 'succeeded'
		WHEN state IN ('terminal', 'uncertain_start', 'suppressed', 'identity_rejected') THEN 'stopped' ELSE 'waiting' END,
		COALESCE(a.failure_class, '')
		FROM person_enrichment_attempts a JOIN person_enrichment_profiles p ON p.fingerprint = a.profile_fingerprint
		WHERE a.attempt_count > 0 AND `+key+" >= "+dbcore.TimeKey(pg, "?")+" ORDER BY "+key+" DESC, a.id DESC", since)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for i := 0; rows.Next(); i++ {
		var at sqliteutil.RequiredTimestamp
		call := ModelUsageCall{Feature: "web_lookups"}
		if err := rows.Scan(&at, &call.Provider, &call.CostMicroUSD, &call.Status, &call.FailureClass); err != nil {
			return err
		}
		call.Time = at.Time.UTC()
		v := u.group(usageKey{day: call.Time.Format(time.DateOnly), feature: call.Feature, provider: call.Provider})
		if call.CostMicroUSD != nil {
			v.pricedLookup = true
		}
		if call.Status == "failed" {
			v.failures++
		} else {
			call.FailureClass = ""
		}
		if i < recentLimit {
			u.recent = append(u.recent, call)
		}
	}
	return rows.Err()
}
