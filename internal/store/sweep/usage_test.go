package sweep_test

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store/sweep"
	"go.kenn.io/msgvault/internal/testutil/brieftest"
)

func TestModelUsageChargedDay(t *testing.T) {
	ctx := t.Context()
	f := brieftest.NewSweepBudget(t, "usage")
	now := brieftest.SweepBudgetNow()
	lease := brieftest.SweepAttemptLease(f)
	var batches []peoplesweep.BudgetReservation
	for i, purpose := range []string{"primary", "repair", "primary", "brief"} {
		req := sweepReservation(f, max(0, i-1), 100, "provider-fingerprint", generousSweepBudget())
		req.Purpose = purpose
		if purpose == "repair" {
			req.CallOrdinal = 1
			req.InputHash = strings.Repeat("d", 64)
		}
		batch, err := f.Work.ReservePersonSweepBudget(ctx, req)
		require.NoError(t, err)
		if i != 2 {
			require.NoError(t, f.Work.MarkPersonSweepBudgetStarted(ctx, batch, lease))
		}
		batches = append(batches, batch)
	}
	_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind(`UPDATE person_sweep_batches SET created_at = ? WHERE attempt_id = ?`), f.Store.TimestampParam(now), f.AttemptID)
	require.NoError(t, err)
	report, err := f.Work.ModelUsage(ctx, now)
	require.NoError(t, err)
	assert.Empty(t, report.Rows)
	assert.Empty(t, report.Recent)

	require.NoError(t, f.Work.FinalizePersonSweepFailure(ctx, peoplesweep.FailureFinalization{
		Lease: lease, AttemptID: f.AttemptID, Class: peoplesweep.FailureTimeout, Reservations: batches,
		Completed: []peoplesweep.CompletedUsage{{Purpose: "primary", UsageKnown: true, Usage: peoplesweep.TokenUsage{InputTokens: 120, OutputTokens: 110}, Latency: 2 * time.Second}},
		RetryAt:   now.Add(2 * time.Hour), FinalizedAt: now.Add(time.Minute),
	}))
	call := peoplesweep.CommitmentReservation{RunID: f.RunID, PersonID: f.PersonID, UTCDate: testSweepUTCDate, Budget: generousSweepBudget(), Estimate: peoplesweep.Usage{Requests: 1, InputTokens: 12, OutputTokens: 3, EstimatedCostMicroUSD: 15}}
	require.NoError(t, f.Store.ReserveCommitmentBudget(ctx, call))
	require.NoError(t, f.Store.SettleCommitmentRunBudget(ctx, call, peoplesweep.CommitmentCall{
		Usage: call.Estimate, ProviderFingerprint: "removed", StartedAt: now.Add(13 * time.Hour), LatencyMilliseconds: 117,
	}))
	// Simulate a pre-upgrade promise charge without any call history.
	_, err = f.Store.DB().ExecContext(ctx, `UPDATE person_sweep_daily_usage SET actual_requests = actual_requests+1,
		actual_input_tokens = actual_input_tokens+8, actual_output_tokens = actual_output_tokens+4, actual_cost_micro_usd = actual_cost_micro_usd+12`)
	require.NoError(t, err)
	checkDay := func() sweep.ModelUsageReport {
		t.Helper()
		got, err := f.Work.ModelUsage(ctx, now)
		require.NoError(t, err)
		var charged, sum [4]int64
		require.NoError(t, f.Store.DB().QueryRowContext(ctx, `SELECT actual_requests, actual_input_tokens, actual_output_tokens, actual_cost_micro_usd FROM person_sweep_daily_usage`).Scan(&charged[0], &charged[1], &charged[2], &charged[3]))
		for _, row := range got.Rows {
			assert.Equal(t, testSweepUTCDate, row.Day)
			sum[0] += row.Calls
			sum[1] += *row.InputTokens
			sum[2] += *row.OutputTokens
			sum[3] += *row.CostMicroUSD
		}
		assert.Equal(t, charged, sum)
		return got
	}
	report = checkDay()
	require.Len(t, report.Recent, 4)
	require.Len(t, report.Rows, 4)
	assert.Equal(t, "briefs", report.Rows[0].Feature)
	assert.Equal(t, int64(1), *report.Rows[0].Failures)
	assert.Equal(t, sweep.ModelUsageRow{Day: testSweepUTCDate, Feature: "not_recorded", Calls: 1, InputTokens: new(int64(8)), OutputTokens: new(int64(4)), CostMicroUSD: new(int64(12))}, report.Rows[1])
	assert.Equal(t, "profile_details", report.Rows[2].Feature)
	assert.Equal(t, int64(2), report.Rows[2].Calls)
	assert.Equal(t, int64(1), *report.Rows[2].Failures)
	assert.Equal(t, "promises", report.Rows[3].Feature)
	assert.Equal(t, "briefs", report.Recent[1].Feature)
	assert.Equal(t, "failed", report.Recent[2].Status) // Repair precedes its primary.
	assert.Equal(t, "succeeded", report.Recent[3].Status)
	for _, c := range report.Recent {
		if c.Status == "failed" {
			assert.Equal(t, "timeout", c.FailureClass)
			assert.Nil(t, c.LatencyMilliseconds)
		} else {
			assert.Empty(t, c.FailureClass)
		}
		if c.Feature == "promises" {
			assert.Equal(t, int64(117), *c.LatencyMilliseconds)
			assert.Equal(t, "Unknown provider", c.Provider)
		}
	}
	next, err := f.Work.ModelUsage(ctx, now.AddDate(0, 0, 1))
	require.NoError(t, err)
	assert.Empty(t, next.Rows)
	assert.Empty(t, next.Recent)
	person, err := f.Store.GetPersonContext(ctx, f.PersonID)
	require.NoError(t, err)
	require.NoError(t, f.Store.DeletePersonContext(ctx, f.PersonID, person.Revision))
	report = checkDay()
	require.Len(t, report.Rows, 2)
	assert.Equal(t, "not_recorded", report.Rows[0].Feature)
	assert.Equal(t, int64(4), report.Rows[0].Calls)
	require.Len(t, report.Recent, 1)
	assert.Equal(t, "promises", report.Recent[0].Feature)
}

func TestModelUsageRecovery(t *testing.T) {
	ctx := t.Context()
	f := brieftest.NewSweepBudget(t, "usage-recovery")
	batch, err := f.Work.ReservePersonSweepBudget(ctx, sweepReservation(f, 0, 250, "provider-fingerprint", generousSweepBudget()))
	require.NoError(t, err)
	require.NoError(t, f.Work.MarkPersonSweepBudgetStarted(ctx, batch, brieftest.SweepAttemptLease(f)))
	_, err = f.Work.RecoverPersonSweepRunsContext(ctx)
	require.NoError(t, err)
	report, err := f.Work.ModelUsage(ctx, brieftest.SweepBudgetNow())
	require.NoError(t, err)
	require.Len(t, report.Rows, 1)
	require.Len(t, report.Recent, 1)
	assert.Equal(t, "failed", report.Recent[0].Status)
	assert.Nil(t, report.Recent[0].LatencyMilliseconds)
	assert.Equal(t, int64(350), *report.Rows[0].CostMicroUSD)
	assert.Equal(t, int64(1), *report.Rows[0].Failures)
}

func TestModelUsageRecentAndHistoricalProfiles(t *testing.T) {
	ctx := t.Context()
	f := brieftest.NewSweepBudget(t, "usage-limit")
	for _, profile := range []struct{ fingerprint, endpoint, policy string }{
		{"first", "https://first.example.test:8080/private", "{}"},
		{"second", "https://second.example.test/private", `{"supplier_label":"Local supplier"}`},
		{"third", "", "{}"},
	} {
		_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind(`INSERT INTO person_inference_profiles
		(fingerprint, provider_kind, endpoint, model, api_key_env, retention_posture, training_posture, allowed_sources, source_since, allow_sensitive, policy_json)
		VALUES (?, 'protocol', ?, 'example', '', '', '', '[]', '2026-01-01', FALSE, ?)`), profile.fingerprint, profile.endpoint, profile.policy)
		require.NoError(t, err)
	}
	now := brieftest.SweepBudgetNow()
	for i := range 51 {
		_, err := f.Store.DB().ExecContext(ctx, f.Store.Rebind(`INSERT INTO person_sweep_commitment_calls
		(run_id, provider_fingerprint, utc_day, input_tokens, output_tokens, cost_micro_usd, latency_milliseconds, created_at)
		VALUES ('old', ?, ?, ?,0,0,0, ?)`), []string{"first", "second", "third"}[i%3], testSweepUTCDate, i, f.Store.TimestampParam(now.Add(time.Duration(i)*time.Second)))
		require.NoError(t, err)
	}
	_, err := f.Store.DB().ExecContext(ctx, `INSERT INTO person_sweep_daily_usage
		(utc_day, actual_requests, actual_input_tokens)
		SELECT utc_day, COUNT(*), SUM(input_tokens) FROM person_sweep_commitment_calls GROUP BY utc_day`)
	require.NoError(t, err)
	report, err := f.Work.ModelUsage(ctx, now)
	require.NoError(t, err)
	require.Len(t, report.Rows, 3)
	require.Len(t, report.Recent, 50)
	for i, c := range report.Recent {
		assert.Equal(t, int64(50-i), *c.InputTokens)
		assert.Equal(t, []string{"first.example.test:8080", "Local supplier", "protocol"}[(50-i)%3], c.Provider)
		assert.Equal(t, "example", *c.Model)
		assert.Nil(t, c.CostMicroUSD)
	}
	for _, row := range report.Rows {
		assert.Equal(t, int64(17), row.Calls)
		assert.Nil(t, row.CostMicroUSD)
	}
}
