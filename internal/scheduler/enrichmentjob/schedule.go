// Package enrichmentjob schedules person enrichment and resumes unfinished runs.
package enrichmentjob

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"go.kenn.io/msgvault/internal/jobctx"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/enrichment"
)

const Name = "person-enrichment"

type Worker interface {
	RunOnce(ctx context.Context, runID int64) (bool, error)
}

// Schedule owns only wake-up ordering. Runs, attempts, retry
// times, provider jobs, and spend remain database-owned.
type Schedule struct {
	scheduler                 *scheduler.Scheduler
	mu                        sync.Mutex
	pending                   []int64
	Store                     *enrichment.Store
	Worker                    Worker
	CatchUpLimit              int
	ActiveProfileFingerprints []string
	runningPageSize           int
}

func (r *Schedule) Wake(ctx context.Context, occurrence time.Time) error {
	if r == nil || r.Store == nil || r.Worker == nil || occurrence.IsZero() ||
		r.CatchUpLimit < 1 || r.CatchUpLimit > 200 {
		return errors.New("person enrichment schedule is invalid")
	}
	pageSize := cmp.Or(r.runningPageSize, 200)
	runs := make([]personenrichment.DurableRun, 0)
	var afterID int64
	var afterRequestedAt time.Time
	for {
		page, err := r.Store.ListRunningRuns(ctx, personenrichment.RunningRunFilter{
			AfterRequestedAt: afterRequestedAt, AfterID: afterID, Limit: pageSize,
		})
		if err != nil {
			return fmt.Errorf("list running person enrichment runs: %w", err)
		}
		runs = append(runs, page...)
		if len(page) < pageSize {
			break
		}
		afterID = page[len(page)-1].ID
		afterRequestedAt = page[len(page)-1].RequestedAt
	}
	for _, run := range runs {
		if err := r.drainRun(ctx, r.Worker, run.ID); err != nil {
			return err
		}
	}
	for {
		queued, err := r.Store.ListQueuedPersonEnrichmentRunsContext(ctx, 200)
		if err != nil {
			return fmt.Errorf("list queued person enrichment runs: %w", err)
		}
		if len(queued) == 0 {
			break
		}
		for _, queuedRun := range queued {
			claimed, ok, err := r.Store.ClaimQueuedPersonEnrichmentRunContext(ctx, queuedRun.ID)
			if err != nil {
				return fmt.Errorf("claim queued person enrichment run %d: %w", queuedRun.ID, err)
			}
			if !ok {
				continue
			}
			if err := r.drainRun(ctx, r.Worker, claimed.ID); err != nil {
				return err
			}
		}
	}

	requestedAt := occurrence.UTC().Truncate(time.Minute)
	run, _, err := r.Store.StartRun(ctx, personenrichment.RunStart{
		Kind: "scheduled", RequestedBy: canonicalOccurrence(requestedAt),
		RequestedAt: requestedAt,
	})
	if err != nil {
		return fmt.Errorf("start scheduled person enrichment run: %w", err)
	}
	if run.State != "running" {
		return nil
	}
	if err := r.catchUp(ctx, requestedAt); err != nil {
		return err
	}
	if err := r.drainRun(ctx, r.Worker, run.ID); err != nil {
		return err
	}
	// A rejected key drops the person's queue row; queue them again so status counts them.
	return r.catchUp(ctx, requestedAt)
}

func (r *Schedule) catchUp(ctx context.Context, now time.Time) error {
	for {
		count, err := r.Store.EnqueueDuePersonEnrichmentContext(
			ctx, now, r.CatchUpLimit, r.ActiveProfileFingerprints)
		if err != nil {
			return fmt.Errorf("catch up person enrichment work: %w", err)
		}
		if count < r.CatchUpLimit {
			return nil
		}
	}
}

func (r *Schedule) drainRun(ctx context.Context, worker Worker, runID int64) error {
	for {
		processed, err := worker.RunOnce(ctx, runID)
		if err != nil {
			return fmt.Errorf("run person enrichment work for run %d: %w", runID, err)
		}
		if !processed {
			break
		}
	}
	err := r.Store.CompleteRun(ctx, runID, personenrichment.RunCompletion{
		State: "", CompletedAt: time.Now().UTC(),
	})
	if errors.Is(err, enrichment.ErrRunNotTerminal) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("complete person enrichment run %d: %w", runID, err)
	}
	return nil
}

func canonicalOccurrence(occurrence time.Time) string {
	return occurrence.UTC().Truncate(time.Minute).Format(time.RFC3339)
}

type Credentials struct {
	Suppression personenrichment.CredentialLookup
	Provider    personenrichment.ProviderCredentialLookup
}

func Prepare(ctx context.Context, st *store.Store, cfg personenrichment.Config, lookup personenrichment.CredentialLookup) (*personenrichment.SuppressionHasher, map[string]personenrichment.ProviderProfile, error) {
	if err := cfg.Validate(); err != nil {
		return nil, nil, err
	}
	if !cfg.Enabled {
		return nil, nil, nil
	}
	repo := enrichment.New(st)
	hasher, err := LoadSuppressionHasher(ctx, repo, cfg, lookup)
	if err != nil {
		return nil, nil, err
	}
	catalog, err := st.BuildPersonFactCatalogContext(ctx, true)
	if err != nil {
		return nil, nil, err
	}
	profiles, err := repo.ResolveEnabledEnrichmentProfiles(ctx, cfg.Providers, catalog, nil)
	return hasher, profiles, err
}

func Register(
	ctx context.Context,
	sched *scheduler.Scheduler,
	st *store.Store,
	enrichmentConfig personenrichment.Config,
	credentials Credentials,
) (*Schedule, error) {
	if enrichmentConfig.Enabled && (sched == nil || st == nil) {
		return nil, errors.New("person enrichment schedule requires scheduler and store")
	}
	if enrichmentConfig.Enabled && (credentials.Suppression == nil || credentials.Provider == nil) {
		return nil, errors.New("person enrichment schedule requires suppression and provider credential lookups")
	}
	hasher, profiles, err := Prepare(ctx, st, enrichmentConfig, credentials.Suppression)
	if err != nil {
		return nil, err
	}
	if !enrichmentConfig.Enabled {
		if st != nil {
			if err := enrichment.New(st).CancelPersonEnrichmentWorkOutsideProfilesContext(ctx, nil); err != nil {
				return nil, fmt.Errorf("cancel disabled person enrichment work: %w", err)
			}
		}
		return nil, nil //nolint:nilnil // Disabled enrichment has no schedule.
	}
	repo := enrichment.New(st)
	factories := make(map[string]personenrichment.ProviderFactory)
	providerConfigs := make(map[string]personenrichment.ProviderConfig)
	providerFingerprints := make(map[string]string)
	activeFingerprints := make([]string, 0, len(enrichmentConfig.Providers))
	for _, configured := range enrichmentConfig.Providers {
		provider := configured
		profile, ok := profiles[provider.Name]
		if !ok {
			continue
		}
		if _, err := repo.EnsurePersonEnrichmentProfile(ctx, profile); err != nil {
			return nil, fmt.Errorf("ensure person enrichment profile %q: %w", provider.Name, err)
		}
		activeFingerprints = append(activeFingerprints, profile.Fingerprint)
		providerConfigs[provider.Name] = provider
		providerFingerprints[provider.Name] = profile.Fingerprint
		switch provider.Kind {
		case personenrichment.ProviderExa:
			factories[provider.Name] = func(config personenrichment.ProviderConfig, credential string) (personenrichment.Provider, error) {
				return personenrichment.NewExaProvider(config, credential, http.DefaultClient)
			}
		case personenrichment.ProviderSixtyfour:
			factories[provider.Name] = func(config personenrichment.ProviderConfig, credential string) (personenrichment.Provider, error) {
				return personenrichment.NewSixtyfourProvider(config, credential, http.DefaultClient)
			}
		default:
			return nil, fmt.Errorf("unsupported person enrichment provider kind %q", provider.Kind)
		}
	}
	if len(factories) == 0 {
		return nil, errors.New("person enrichment has no structurally valid enabled provider")
	}
	if err := repo.CancelPersonEnrichmentWorkOutsideProfilesContext(ctx, activeFingerprints); err != nil {
		return nil, fmt.Errorf("cancel unavailable person enrichment work: %w", err)
	}
	gate, err := personenrichment.NewProviderBoundEgressGate(repo, repo, hasher, credentials.Provider)
	if err != nil {
		return nil, fmt.Errorf("configure person enrichment egress: %w", err)
	}
	newWorker := func(since time.Time) (Worker, error) {
		return personenrichment.NewWorker(repo, st, *gate, factories, personenrichment.WorkerOptions{
			PauseSince: since, Owner: "daemon-person-enrichment", LeaseDuration: enrichmentConfig.LeaseDuration,
			RenewEvery: enrichmentConfig.LeaseDuration / 4, Clock: time.Now,
			Jitter:               func(delay time.Duration) time.Duration { return delay },
			ProviderConfigs:      providerConfigs,
			ProviderFingerprints: providerFingerprints,
		})
	}
	worker, err := newWorker(time.Time{})
	if err != nil {
		return nil, fmt.Errorf("configure person enrichment worker: %w", err)
	}
	runner := &Schedule{
		scheduler: sched,
		Store:     repo, Worker: worker, CatchUpLimit: min(enrichmentConfig.BatchSize, 200),
		ActiveProfileFingerprints: activeFingerprints,
	}
	if err := sched.AddJob(scheduler.Job{
		Name: Name, Schedule: enrichmentConfig.Schedule,
		Run: func(ctx context.Context) error {
			return runner.Wake(ctx, time.Now())
		},
	}); err != nil {
		return nil, err
	}
	if err := sched.AddJob(scheduler.Job{Name: researchJob, CooperativePreemption: true, Run: func(ctx context.Context) error {
		return runner.runPending(ctx, newWorker)
	}}); err != nil {
		return nil, err
	}
	return runner, nil
}

const researchJob = "person-research"

func (r *Schedule) RunNow(run *personenrichment.DurableRun) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, run.ID)
	_, err := r.scheduler.StartJob(researchJob, false)
	if err != nil {
		r.pending = r.pending[:len(r.pending)-1]
	}
	return err
}

func (r *Schedule) runPending(ctx context.Context, newWorker func(time.Time) (Worker, error)) error {
	var failures error
	for ctx.Err() == nil && !jobctx.PreemptionRequested(ctx) {
		r.mu.Lock()
		if len(r.pending) == 0 {
			r.mu.Unlock()
			break
		}
		id := r.pending[0]
		r.pending = r.pending[1:]
		r.mu.Unlock()
		run, err := r.Store.GetPersonEnrichmentRunContext(ctx, id)
		if err == nil && run.State == "running" {
			var worker Worker
			worker, err = newWorker(time.Now().UTC())
			if err == nil {
				err = r.drainRun(ctx, worker, id)
			}
		}
		if err != nil {
			failures = errors.Join(failures, err)
		}
	}
	return failures
}
