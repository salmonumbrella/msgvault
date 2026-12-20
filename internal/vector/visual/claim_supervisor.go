package visual

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

type claimSupervisorKey struct{}

type supervisedClaim struct {
	mu       sync.Mutex
	claim    store.VisualWorkClaim
	finished bool
	producer *sharedInput
	stop     chan struct{}
}

// claimSupervisor owns claims from reconciliation until their final mutation.
// Its per-claim mutex prevents a renewal from racing a normal finalization.
type claimSupervisor struct {
	archive *store.Store
	config  WorkerConfig
	ctx     context.Context
	cancel  context.CancelFunc
	mu      sync.Mutex
	claims  map[string]*supervisedClaim
	err     error
	wg      sync.WaitGroup
}

func supervisorFromContext(ctx context.Context) *claimSupervisor {
	supervisor, _ := ctx.Value(claimSupervisorKey{}).(*claimSupervisor)
	return supervisor
}

// SupervisePass covers reconciliation as well as provider and backend work.
// The caller must invoke the returned finish function after the pass returns.
func (w *Worker) SupervisePass(ctx context.Context) (context.Context, func() error) {
	passCtx, cancel := context.WithCancel(ctx)
	s := &claimSupervisor{
		archive: w.archive, config: w.config, ctx: passCtx, cancel: cancel,
		claims: make(map[string]*supervisedClaim),
	}
	return context.WithValue(passCtx, claimSupervisorKey{}, s), s.finish
}

func (s *claimSupervisor) register(claim store.VisualWorkClaim) {
	s.mu.Lock()
	if s.claims[claim.WaiterToken] != nil {
		s.mu.Unlock()
		return
	}
	item := &supervisedClaim{claim: claim, stop: make(chan struct{})}
	s.claims[claim.WaiterToken] = item
	s.wg.Add(1)
	s.mu.Unlock()
	go s.renew(item)
}

func (s *claimSupervisor) snapshot() []*supervisedClaim {
	s.mu.Lock()
	defer s.mu.Unlock()
	claims := make([]*supervisedClaim, 0, len(s.claims))
	for _, claim := range s.claims {
		claims = append(claims, claim)
	}
	return claims
}

func (s *claimSupervisor) renew(item *supervisedClaim) {
	defer s.wg.Done()
	ticker := time.NewTicker(s.config.RenewInterval)
	defer ticker.Stop()
	for {
		select {
		case <-item.stop:
			return
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			item.mu.Lock()
			if !item.finished {
				err := s.archive.RenewVisualWork(s.ctx, item.claim, s.config.Now(), s.config.LeaseDuration)
				if producer := item.producer; err == nil && producer != nil {
					err = s.archive.RenewSharedVisualProducer(s.ctx, producer.request, producer.entry.ProducerToken)
				}
				if err != nil && s.ctx.Err() == nil {
					s.mu.Lock()
					s.err = fmt.Errorf("renew visual work claim: %w", err)
					s.mu.Unlock()
					s.cancel()
					item.mu.Unlock()
					return
				}
			}
			item.mu.Unlock()
		}
	}
}

// claimMutation serializes a store mutation with renewal. A successful final
// mutation, or an obsolete claim, is removed before renewal may run again.
func claimMutation(ctx context.Context, claim store.VisualWorkClaim, final bool, mutate func() error) error {
	return mutateSupervisedClaim(ctx, claim, func(*supervisedClaim) (bool, error) { return final, mutate() })
}

func mutateSupervisedClaim(ctx context.Context, claim store.VisualWorkClaim, mutate func(*supervisedClaim) (bool, error)) error {
	s := supervisorFromContext(ctx)
	if s == nil {
		_, err := mutate(&supervisedClaim{})
		return err
	}
	s.mu.Lock()
	item := s.claims[claim.WaiterToken]
	s.mu.Unlock()
	if item == nil {
		_, err := mutate(&supervisedClaim{})
		return err
	}
	item.mu.Lock()
	defer item.mu.Unlock()
	if item.finished {
		return store.ErrVisualClaimLost
	}
	final, err := mutate(item)
	if errors.Is(err, store.ErrVisualSourceChanged) || errors.Is(err, store.ErrVisualOwnerMissing) {
		// An obsolete owner may have been rejected before the store released
		// the claim. Make it immediately retryable before dropping supervision.
		releaseErr := s.archive.ReleaseVisualWork(context.WithoutCancel(ctx), claim)
		if releaseErr != nil && !errors.Is(releaseErr, store.ErrVisualClaimLost) {
			return fmt.Errorf("release obsolete visual work: %w", releaseErr)
		}
	}
	if (final && err == nil) || errors.Is(err, store.ErrVisualClaimLost) ||
		errors.Is(err, store.ErrVisualSourceChanged) || errors.Is(err, store.ErrVisualOwnerMissing) {
		item.finished = true
		close(item.stop)
		s.mu.Lock()
		delete(s.claims, claim.WaiterToken)
		s.mu.Unlock()
	}
	return err
}

func releaseClaim(ctx context.Context, archive *store.Store, claim store.VisualWorkClaim) error {
	return claimMutation(ctx, claim, true, func() error { return archive.ReleaseVisualWork(ctx, claim) })
}

func rejectClaim(ctx context.Context, archive *store.Store, claim store.VisualWorkClaim, outcome store.VisualOutcome) error {
	return claimMutation(ctx, claim, true, func() error { return archive.RejectVisualPublication(ctx, claim, outcome) })
}

func restoreClaim(ctx context.Context, archive *store.Store, prepared store.PreparedVisualPublication, token string) error {
	return claimMutation(ctx, prepared.Claim, true, func() error { return archive.RestoreVisualPublication(ctx, prepared, token) })
}

func prepareClaim(ctx context.Context, archive *store.Store, prepared store.PreparedVisualPublication) (string, error) {
	var token string
	err := claimMutation(ctx, prepared.Claim, false, func() error {
		var err error
		token, err = archive.PrepareVisualPublication(ctx, prepared)
		return err
	})
	return token, err
}

func (s *claimSupervisor) finish() error {
	s.cancel()
	s.wg.Wait()
	s.mu.Lock()
	err := s.err
	s.mu.Unlock()
	// Cleanup must still run after parent cancellation or lease loss.
	ctx := context.WithoutCancel(s.ctx)
	for _, item := range s.snapshot() {
		if releaseErr := s.archive.ReleaseVisualWork(ctx, item.claim); releaseErr != nil && !errors.Is(releaseErr, store.ErrVisualClaimLost) {
			err = errors.Join(err, fmt.Errorf("release visual work: %w", releaseErr))
		}
	}
	return err
}
