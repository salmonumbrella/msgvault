package visual

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

type fakeVisualProvider struct {
	mu       sync.Mutex
	calls    int
	callback func([]DocumentInput)
	embed    func(context.Context, []DocumentInput) ([]EmbeddingResult, error)
}

type fakePreparedDocuments struct {
	documents []DocumentInput
	embedFunc func(context.Context, []DocumentInput) ([]EmbeddingResult, error)
}

func (p fakePreparedDocuments) embed(ctx context.Context) ([]EmbeddingResult, error) {
	return p.embedFunc(ctx, p.documents)
}

type fakePreparingVisualProvider struct {
	*fakeVisualProvider
	prepareFunc func(context.Context, []DocumentInput) (preparedDocuments, error)
}

func (p *fakePreparingVisualProvider) prepareDocuments(ctx context.Context, documents []DocumentInput) (preparedDocuments, error) {
	return p.prepareFunc(ctx, documents)
}

func (p *fakeVisualProvider) EmbedDocuments(
	ctx context.Context,
	documents []DocumentInput,
) ([]EmbeddingResult, error) {
	p.mu.Lock()
	p.calls++
	p.mu.Unlock()
	if p.callback != nil {
		p.callback(documents)
	}
	if p.embed != nil {
		return p.embed(ctx, documents)
	}
	results := make([]EmbeddingResult, len(documents))
	for index := range documents {
		results[index] = EmbeddingResult{
			Owner: documents[index].Owner, Vector: []float32{float32(index + 1), 2},
		}
	}
	return results, nil
}

func (p *fakeVisualProvider) EmbedQuery(context.Context, QueryInput) ([]float32, Usage, error) {
	return nil, Usage{}, errors.New("not implemented")
}

func (p *fakeVisualProvider) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type fakeVisualBackend struct {
	mu             sync.Mutex
	vectors        map[VectorToken][]float32
	deleted        []VectorToken
	putErr         error
	deleteErr      error
	putPublication func(VectorToken)
}

func newFakeVisualBackend() *fakeVisualBackend {
	return &fakeVisualBackend{vectors: make(map[VectorToken][]float32)}
}

func (b *fakeVisualBackend) PutUnpublished(
	_ context.Context,
	token VectorToken,
	vector []float32,
) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.putErr != nil {
		return b.putErr
	}
	b.vectors[token] = append([]float32(nil), vector...)
	if b.putPublication != nil {
		b.putPublication(token)
	}
	return nil
}

func (b *fakeVisualBackend) DeleteTokens(_ context.Context, tokens []VectorToken) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deleteErr != nil {
		return b.deleteErr
	}
	for _, token := range tokens {
		delete(b.vectors, token)
		b.deleted = append(b.deleted, tokens...)
	}
	return nil
}

func (b *fakeVisualBackend) Search(context.Context, SearchRequest) ([]Hit, error) {
	return nil, nil
}

func (b *fakeVisualBackend) LoadOwnerVector(context.Context, GenerationID, Owner) ([]float32, error) {
	return nil, errors.New("not implemented")
}

func TestVisualWorkerPublishesOnlyAfterUnreachableVectorWrite(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f, generation, work := workerFixture(t, 1)
	provider := &fakeVisualProvider{}
	backend := newFakeVisualBackend()
	backend.putPublication = func(token VectorToken) {
		publication, err := f.Store.GetVisualPublication(
			t.Context(), generation.ID, work[0].Candidate.Owner,
		)
		require.NoError(err)
		assert.Equal(store.VisualPublicationStale, publication.State)
		assert.Empty(publication.CurrentVectorToken)
		assert.Equal(string(token), publication.PendingVectorToken)
	}
	worker := newTestVisualWorker(t, f, provider, backend)

	result, err := worker.Run(t.Context(), work)
	require.NoError(err)
	assert.Equal(int64(1), result.ProviderRequests)
	assert.Equal(int64(1), result.Published)
	assert.Equal(int64(1), result.Attempted)
	assert.Equal(int64(1), result.Succeeded)
	assert.Zero(result.Failed)
	assert.Zero(result.Skipped)
	publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
	require.NoError(err)
	assert.Equal(store.VisualPublicationCurrent, publication.State)
	assert.Equal(work[0].Document.Revision, publication.PublishedRevision)
	assert.NotEmpty(publication.CurrentVectorToken)
	assert.Equal([]float32{1, 2}, backend.vectors[VectorToken(publication.CurrentVectorToken)])
}

func TestBuiltinWorkerStopsAfterFailedReconnect(t *testing.T) {
	f, generation, work := workerFixture(t, 6)
	server := httptest.NewServer(nil)
	endpoint := server.URL
	server.Close()
	attempts := 0
	provider := NewBuiltinProvider(func(context.Context) (string, error) {
		attempts++
		if attempts == 1 {
			return endpoint, nil
		}
		return "", errors.New("server unavailable")
	}, server.Client(), "test")
	worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())
	worker.config.MaxBatchItems = 1
	_, err := worker.Run(t.Context(), work)
	require.ErrorIs(t, err, ErrProviderConfiguration)
	assert.Equal(t, 2, attempts)
	claims, err := f.Store.CountActiveVisualClaims(t.Context(), generation.ID, time.Now())
	require.NoError(t, err)
	assert.Zero(t, claims)
}

func TestVisualWorkerSplitsSizeRejectedBatchesWithoutTruncatingMedia(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f, _, work := workerFixture(t, 2)
	provider := &fakeVisualProvider{embed: func(_ context.Context, documents []DocumentInput) ([]EmbeddingResult, error) {
		if len(documents) > 1 {
			return nil, ErrProviderBatchTooLarge
		}
		return []EmbeddingResult{{Owner: documents[0].Owner, Vector: []float32{1, 2}}}, nil
	}}
	backend := newFakeVisualBackend()
	worker := newTestVisualWorker(t, f, provider, backend)

	result, err := worker.Run(t.Context(), work)
	require.NoError(err)
	assert.Equal(int64(3), result.ProviderRequests)
	assert.Equal(int64(2), result.Published)
	assert.Equal(3, provider.callCount())
}

func TestVisualWorkerRecordsTerminalSingletonSizeAndRetryableMalformedResponse(t *testing.T) {
	t.Run("terminal singleton", func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		f, generation, work := workerFixture(t, 1)
		provider := &fakeVisualProvider{embed: func(context.Context, []DocumentInput) ([]EmbeddingResult, error) {
			return nil, ErrProviderBatchTooLarge
		}}
		worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())

		result, err := worker.Run(t.Context(), work)
		require.NoError(err)
		assert.Equal(int64(1), result.Terminal)
		publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
		require.NoError(err)
		assert.Equal("terminal", publication.OutcomeKind)
		assert.Equal(string(ReasonProviderLimit), publication.OutcomeReason)
	})

	t.Run("retryable malformed", func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		f, generation, work := workerFixture(t, 1)
		provider := &fakeVisualProvider{embed: func(context.Context, []DocumentInput) ([]EmbeddingResult, error) {
			return []EmbeddingResult{{Owner: work[0].Document.Owner, Vector: []float32{1}}}, nil
		}}
		worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())

		result, err := worker.Run(t.Context(), work)
		require.NoError(err)
		assert.Equal(int64(1), result.Retryable)
		publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
		require.NoError(err)
		assert.Equal("retryable", publication.OutcomeKind)
		assert.Equal("provider_malformed_response", publication.OutcomeReason)
	})
}

func TestVisualWorkerDiscardsLateResultAfterSourceChange(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f, generation, work := workerFixture(t, 1)
	provider := &fakeVisualProvider{callback: func([]DocumentInput) {
		_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(
			`UPDATE messages SET subject = ? WHERE id = ?`),
			"changed during provider request", work[0].Candidate.Owner.MessageID)
		require.NoError(err)
	}}
	backend := newFakeVisualBackend()
	worker := newTestVisualWorker(t, f, provider, backend)

	result, err := worker.Run(t.Context(), work)
	require.NoError(err)
	assert.Equal(int64(1), result.Obsolete)
	assert.Zero(result.Published)
	assert.Equal(int64(1), result.Attempted)
	assert.Zero(result.Succeeded)
	assert.Zero(result.Failed)
	assert.Equal(int64(1), result.Skipped)
	assert.Equal(result.Attempted, result.Succeeded+result.Failed+result.Skipped)
	assert.Empty(backend.vectors)
	publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
	require.NoError(err)
	assert.NotEqual(store.VisualPublicationCurrent, publication.State)
	assert.Empty(publication.CurrentVectorToken)
}

func TestVisualWorkerVectorWriteFailureLeavesNothingVisibleAndReleasesClaim(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f, generation, work := workerFixture(t, 1)
	backend := newFakeVisualBackend()
	backend.putErr = errors.New("synthetic vector disk failure")
	worker := newTestVisualWorker(t, f, &fakeVisualProvider{}, backend)

	_, err := worker.Run(t.Context(), work)
	require.ErrorContains(err, "synthetic vector disk failure")
	publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
	require.NoError(err)
	assert.Equal(store.VisualPublicationStale, publication.State)
	assert.Empty(publication.CurrentVectorToken)
	assert.Empty(backend.vectors)

	_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
		GenerationID: generation.ID, Owner: work[0].Candidate.Owner,
		ProposedRevision: work[0].Document.Revision, LeaseOwner: "successor",
		Now: time.Now().UTC(), LeaseDuration: time.Minute, SourceFence: work[0].Claim.SourceFence,
	})
	require.NoError(err)
	assert.True(acquired, "released failed work must be immediately reclaimable")
}

func TestVisualWorkerRejectsObsoleteFenceAndNonFiniteProviderVector(t *testing.T) {
	t.Run("obsolete fence", func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		f, _, work := workerFixture(t, 1)
		request := store.VisualClaimRequest{
			GenerationID: work[0].Claim.GenerationID, Owner: work[0].Candidate.Owner,
			ProposedRevision: work[0].Document.Revision, LeaseOwner: "successor",
			Now: work[0].Claim.LeaseExpiresAt.Add(time.Second), LeaseDuration: time.Minute,
			SourceFence: work[0].Claim.SourceFence,
		}
		_, acquired, err := f.Store.ClaimVisualWork(t.Context(), request)
		require.NoError(err)
		require.True(acquired)
		worker := newTestVisualWorker(t, f, &fakeVisualProvider{}, newFakeVisualBackend())

		result, err := worker.Run(t.Context(), work)
		require.NoError(err)
		assert.Equal(int64(1), result.Obsolete)
		assert.Zero(result.Published)
	})

	t.Run("non finite", func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		f, generation, work := workerFixture(t, 1)
		provider := &fakeVisualProvider{embed: func(context.Context, []DocumentInput) ([]EmbeddingResult, error) {
			return []EmbeddingResult{{Owner: work[0].Document.Owner, Vector: []float32{1, float32(math.Inf(1))}}}, nil
		}}
		worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())
		result, err := worker.Run(t.Context(), work)
		require.NoError(err)
		assert.Equal(int64(1), result.Retryable)
		publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
		require.NoError(err)
		assert.Equal("provider_malformed_response", publication.OutcomeReason)
	})
}

func TestVisualWorkerRenewsClaimsDuringProviderRequest(t *testing.T) {
	f, _, work := workerFixture(t, 1)
	// Keep database setup and cleanup outside the bubble. Map its fake clock
	// onto the fixture's claim timestamps for both SQLite and PostgreSQL.
	claimStart := time.Now().UTC()
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		assert := assert.New(t)
		start := time.Now()
		now := func() time.Time { return claimStart.Add(time.Since(start)) }
		const leaseDuration = 100 * time.Millisecond
		require.NoError(f.Store.RenewVisualWork(t.Context(), work[0].Claim, now(), leaseDuration))
		providerRelease := make(chan struct{})
		provider := &fakeVisualProvider{embed: func(ctx context.Context, documents []DocumentInput) ([]EmbeddingResult, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-providerRelease:
				return []EmbeddingResult{{Owner: documents[0].Owner, Vector: []float32{1, 2}}}, nil
			}
		}}
		worker, err := NewWorker(f.Store, provider, newFakeVisualBackend(), WorkerConfig{
			Dimension: 2, ProviderTimeout: 50 * time.Millisecond,
			LeaseDuration: leaseDuration, RenewInterval: 5 * time.Millisecond, Now: now,
		})
		require.NoError(err)

		var result WorkerResult
		var runErr error
		go func() { result, runErr = worker.Run(t.Context(), work) }()
		synctest.Wait()
		// Advance fake time through several renewals while the provider remains
		// blocked. Real database latency does not consume the provider timeout.
		synctest.Sleep(30 * time.Millisecond)
		_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
			GenerationID: work[0].Claim.GenerationID, Owner: work[0].Candidate.Owner,
			ProposedRevision: work[0].Document.Revision, LeaseOwner: "successor",
			Now: claimStart.Add(leaseDuration + time.Millisecond), LeaseDuration: time.Minute,
			SourceFence: work[0].Claim.SourceFence,
		})
		close(providerRelease)
		synctest.Wait()
		require.NoError(err)
		assert.False(acquired, "renewal must keep the claim live beyond its original expiry")
		require.NoError(runErr)
		assert.Equal(int64(1), result.Published)
	})
}

func TestVisualPassRenewsClaimBetweenReconciliationAndWorker(t *testing.T) {
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	testVisualCandidate(t, f, "handoff-message", strings.Repeat("a", 64))
	reconciler := testReconciler(t, f, generation.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/handoff")
	claimStart := time.Now().UTC()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		now := func() time.Time { return claimStart.Add(time.Since(start)) }
		const leaseDuration = 100 * time.Millisecond
		reconciler.config.Now = now
		reconciler.config.LeaseDuration = leaseDuration
		worker, err := NewWorker(f.Store, &fakeVisualProvider{}, newFakeVisualBackend(), WorkerConfig{
			Dimension: 2, ProviderTimeout: 50 * time.Millisecond, LeaseDuration: leaseDuration,
			RenewInterval: 10 * time.Millisecond, MaxBatchItems: 1, Now: now,
		})
		require.NoError(t, err)
		ctx, finish := worker.SupervisePass(t.Context())
		finished := false
		defer func() {
			if !finished {
				_ = finish()
			}
		}()
		result, err := reconciler.FullReconcile(ctx)
		require.NoError(t, err)
		require.Len(t, result.Work, 1)
		synctest.Sleep(250 * time.Millisecond)
		item := result.Work[0]
		_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
			GenerationID: item.Claim.GenerationID, Owner: item.Candidate.Owner,
			ProposedRevision: item.Document.Revision, LeaseOwner: "successor",
			Now: now(), LeaseDuration: time.Minute, SourceFence: item.Claim.SourceFence,
		})
		require.NoError(t, err)
		assert.False(t, acquired, "the claim must remain live before worker handoff")
		worked, err := worker.Run(ctx, result.Work)
		require.NoError(t, err)
		assert.Equal(t, int64(1), worked.Published)
		err = finish()
		finished = true
		require.NoError(t, err)
	})
}

func TestVisualPassReleasesClaimWhenReconciliationCannotHandOff(t *testing.T) {
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	testVisualCandidate(t, f, "aborted-handoff", strings.Repeat("a", 64))
	reconciler := testReconciler(t, f, generation.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/aborted")
	worker := newTestVisualWorker(t, f, &fakeVisualProvider{}, newFakeVisualBackend())
	ctx, finish := worker.SupervisePass(t.Context())
	finished := false
	defer func() {
		if !finished {
			_ = finish()
		}
	}()
	result, err := reconciler.FullReconcile(ctx)
	require.NoError(t, err)
	require.Len(t, result.Work, 1)
	err = finish()
	finished = true
	require.NoError(t, err)
	item := result.Work[0]
	_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
		GenerationID: item.Claim.GenerationID, Owner: item.Candidate.Owner,
		ProposedRevision: item.Document.Revision, LeaseOwner: "successor",
		Now: time.Now().UTC(), LeaseDuration: time.Minute, SourceFence: item.Claim.SourceFence,
	})
	require.NoError(t, err)
	assert.True(t, acquired, "unfinished reconciliation work must be immediately reclaimable")
}

func TestVisualPassCancelsAfterClaimLoss(t *testing.T) {
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	testVisualCandidate(t, f, "lost-handoff", strings.Repeat("a", 64))
	reconciler := testReconciler(t, f, generation.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/lost")
	synctest.Test(t, func(t *testing.T) {
		worker, err := NewWorker(f.Store, &fakeVisualProvider{}, newFakeVisualBackend(), WorkerConfig{
			Dimension: 2, ProviderTimeout: time.Second, LeaseDuration: 2 * time.Second,
			RenewInterval: 10 * time.Millisecond, MaxBatchItems: 1,
		})
		require.NoError(t, err)
		ctx, finish := worker.SupervisePass(t.Context())
		finished := false
		defer func() {
			if !finished {
				_ = finish()
			}
		}()
		result, err := reconciler.FullReconcile(ctx)
		require.NoError(t, err)
		require.Len(t, result.Work, 1)
		claim := result.Work[0].Claim
		_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`DELETE FROM visual_work_claims WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=?`), claim.GenerationID, claim.Owner.MessageID, claim.Owner.BlobHash, claim.Owner.MediaInputKey)
		require.NoError(t, err)
		synctest.Sleep(20 * time.Millisecond)
		require.ErrorIs(t, ctx.Err(), context.Canceled)
		_, err = prepareClaim(ctx, f.Store, store.PreparedVisualPublication{
			Claim: claim, RepresentativeAttachmentID: result.Work[0].Candidate.RepresentativeAttachmentID,
			Role: result.Work[0].Candidate.Role, RoleSource: result.Work[0].Candidate.RoleSource,
		})
		require.Error(t, err, "lost authority must not prepare a publication")
		err = finish()
		finished = true
		require.ErrorIs(t, err, store.ErrVisualClaimLost)
	})
}

func TestVisualPassBlockedFinalizationDoesNotStopOtherRenewals(t *testing.T) {
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	testVisualCandidate(t, f, "first-handoff", strings.Repeat("a", 64))
	testVisualCandidate(t, f, "second-handoff", strings.Repeat("b", 64))
	reconciler := testReconciler(t, f, generation.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/independent-renewal")
	reconciler.config.LeaseDuration = 2 * time.Second
	worker, err := NewWorker(f.Store, &fakeVisualProvider{}, newFakeVisualBackend(), WorkerConfig{
		Dimension: 2, ProviderTimeout: time.Second, LeaseDuration: 2 * time.Second,
		RenewInterval: 10 * time.Millisecond, MaxBatchItems: 1,
	})
	require.NoError(t, err)
	ctx, finish := worker.SupervisePass(t.Context())
	finished := false
	defer func() {
		if !finished {
			_ = finish()
		}
	}()
	result, err := reconciler.FullReconcile(ctx)
	require.NoError(t, err)
	require.Len(t, result.Work, 2)
	first, second := result.Work[0].Claim, result.Work[1].Claim
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	released := false
	go func() {
		done <- claimMutation(ctx, first, true, func() error {
			close(started)
			<-release
			return f.Store.ReleaseVisualWork(ctx, first)
		})
	}()
	defer func() {
		if !released {
			close(release)
			<-done
		}
	}()
	<-started
	// Wait for the database to show a renewed second lease while the first
	// claim is still blocked in its final mutation.
	require.Eventually(t, func() bool {
		var expiry time.Time
		err := f.Store.DB().QueryRowContext(t.Context(), f.Store.Rebind(`SELECT lease_expires_at FROM visual_work_claims WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=? AND proposed_revision=?`), second.GenerationID, second.Owner.MessageID, second.Owner.BlobHash, second.Owner.MediaInputKey, second.ProposedRevision).Scan(&expiry)
		return err == nil && expiry.After(second.LeaseExpiresAt)
	}, 5*time.Second, 10*time.Millisecond)
	close(release)
	released = true
	require.NoError(t, <-done)
	err = finish()
	finished = true
	require.NoError(t, err)
}

func TestVisualPassRenewsDuringBackendWrite(t *testing.T) {
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	testVisualCandidate(t, f, "backend-handoff", strings.Repeat("a", 64))
	reconciler := testReconciler(t, f, generation.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/backend-renewal")
	reconciler.config.LeaseDuration = 2 * time.Second
	started := make(chan struct{})
	release := make(chan struct{})
	backend := newFakeVisualBackend()
	backend.putPublication = func(VectorToken) {
		close(started)
		<-release
	}
	worker, err := NewWorker(f.Store, &fakeVisualProvider{}, backend, WorkerConfig{
		Dimension: 2, ProviderTimeout: time.Second, LeaseDuration: 2 * time.Second,
		RenewInterval: 10 * time.Millisecond, MaxBatchItems: 1,
	})
	require.NoError(t, err)
	ctx, finish := worker.SupervisePass(t.Context())
	finished := false
	defer func() {
		if !finished {
			_ = finish()
		}
	}()
	result, err := reconciler.FullReconcile(ctx)
	require.NoError(t, err)
	require.Len(t, result.Work, 1)
	claim := result.Work[0].Claim
	done := make(chan error, 1)
	go func() {
		_, err := worker.Run(ctx, result.Work)
		done <- err
	}()
	released := false
	defer func() {
		if !released {
			close(release)
			<-done
		}
	}()
	select {
	case <-started:
	case err := <-done:
		released = true
		require.FailNow(t, "worker exited before backend write", "%v", err)
	}
	readExpiry := func() (time.Time, error) {
		var expiry time.Time
		err := f.Store.DB().QueryRowContext(t.Context(), f.Store.Rebind(`SELECT lease_expires_at FROM visual_work_claims WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=? AND proposed_revision=?`), claim.GenerationID, claim.Owner.MessageID, claim.Owner.BlobHash, claim.Owner.MediaInputKey, claim.ProposedRevision).Scan(&expiry)
		return expiry, err
	}
	before, err := readExpiry()
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		expiry, err := readExpiry()
		return err == nil && expiry.After(before)
	}, 5*time.Second, 10*time.Millisecond)
	close(release)
	released = true
	require.NoError(t, <-done)
	err = finish()
	finished = true
	require.NoError(t, err)
}

func TestVisualWorkerCanceledRunReleasesClaims(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f, _, work := workerFixture(t, 1)
	provider := &fakeVisualProvider{embed: func(ctx context.Context, _ []DocumentInput) ([]EmbeddingResult, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := worker.Run(ctx, work)
	require.ErrorIs(err, context.Canceled)
	_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
		GenerationID: work[0].Claim.GenerationID, Owner: work[0].Candidate.Owner,
		ProposedRevision: work[0].Document.Revision, LeaseOwner: "successor",
		Now: time.Now().UTC(), LeaseDuration: time.Minute, SourceFence: work[0].Claim.SourceFence,
	})
	require.NoError(err)
	assert.True(acquired, "canceled work must be immediately reclaimable")
}

func TestVisualWorkerProviderDeadlineDoesNotStopLaterOwner(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		t.Run(fmt.Sprintf("configuration_wrapper_%t", wrapped), func(t *testing.T) {
			f, generation, work := workerFixture(t, 2)
			provider := &fakeVisualProvider{embed: func(ctx context.Context, documents []DocumentInput) ([]EmbeddingResult, error) {
				if documents[0].Owner == work[0].Document.Owner {
					<-ctx.Done()
					if wrapped {
						return nil, providerError(ErrProviderConfiguration, 0, ctx.Err())
					}
					return nil, ctx.Err()
				}
				return []EmbeddingResult{{Owner: documents[0].Owner, Vector: []float32{1, 2}}}, nil
			}}
			worker, err := NewWorker(f.Store, provider, newFakeVisualBackend(), WorkerConfig{
				Dimension: 2, ProviderTimeout: 40 * time.Millisecond, LeaseDuration: 2 * time.Second,
				RenewInterval: 100 * time.Millisecond, MaxBatchItems: 1,
			})
			require.NoError(t, err)
			result, err := worker.Run(t.Context(), work)
			require.NoError(t, err)
			assert.Equal(t, int64(1), result.Retryable)
			assert.Equal(t, int64(1), result.Published)
			assert.Equal(t, 2, provider.callCount())
			publication, err := f.Store.GetVisualPublication(t.Context(), generation.ID, work[0].Candidate.Owner)
			require.NoError(t, err)
			assert.Equal(t, OutcomeRetryable, publication.OutcomeKind)
			assert.Equal(t, "provider_timeout", publication.OutcomeReason)
		})
	}
}

func TestVisualWorkerPreparationAndInferenceHaveSeparateDeadlines(t *testing.T) {
	f, _, work := workerFixture(t, 1)
	synctest.Test(t, func(t *testing.T) {
		provider := &fakePreparingVisualProvider{fakeVisualProvider: &fakeVisualProvider{}}
		provider.prepareFunc = func(ctx context.Context, documents []DocumentInput) (preparedDocuments, error) {
			synctest.Sleep(40 * time.Millisecond)
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return fakePreparedDocuments{documents: documents, embedFunc: func(ctx context.Context, docs []DocumentInput) ([]EmbeddingResult, error) {
				synctest.Sleep(40 * time.Millisecond)
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return []EmbeddingResult{{Owner: docs[0].Owner, Vector: []float32{1, 2}}}, nil
			}}, nil
		}
		worker, err := NewWorker(f.Store, provider, newFakeVisualBackend(), WorkerConfig{
			Dimension: 2, ProviderTimeout: 50 * time.Millisecond, LeaseDuration: 2 * time.Second,
			RenewInterval: 100 * time.Millisecond, MaxBatchItems: 1,
		})
		require.NoError(t, err)
		result, err := worker.Run(t.Context(), work)
		require.NoError(t, err)
		assert.Equal(t, int64(1), result.Published)
		assert.Equal(t, int64(1), result.ProviderRequests)
		assert.Zero(t, provider.callCount(), "dispatch must use the retained prepared input")
	})
}

func TestVisualWorkerPreparationDeadlineDoesNotStopLaterOwner(t *testing.T) {
	f, _, work := workerFixture(t, 2)
	synctest.Test(t, func(t *testing.T) {
		provider := &fakePreparingVisualProvider{fakeVisualProvider: &fakeVisualProvider{}}
		provider.prepareFunc = func(ctx context.Context, documents []DocumentInput) (preparedDocuments, error) {
			if documents[0].Owner == work[0].Document.Owner {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return fakePreparedDocuments{documents: documents, embedFunc: func(_ context.Context, docs []DocumentInput) ([]EmbeddingResult, error) {
				return []EmbeddingResult{{Owner: docs[0].Owner, Vector: []float32{1, 2}}}, nil
			}}, nil
		}
		worker, err := NewWorker(f.Store, provider, newFakeVisualBackend(), WorkerConfig{
			Dimension: 2, ProviderTimeout: 50 * time.Millisecond, LeaseDuration: 2 * time.Second,
			RenewInterval: 100 * time.Millisecond, MaxBatchItems: 1,
		})
		require.NoError(t, err)
		result, err := worker.Run(t.Context(), work)
		require.NoError(t, err)
		assert.Equal(t, int64(1), result.Retryable)
		assert.Equal(t, int64(1), result.Published)
		assert.Equal(t, int64(1), result.ProviderRequests, "preparation timeout must not count as a provider request")
	})
}

func TestVisualWorkerParentCancellationStopsLaterOwner(t *testing.T) {
	f, _, work := workerFixture(t, 2)
	started := make(chan struct{})
	provider := &fakeVisualProvider{embed: func(ctx context.Context, _ []DocumentInput) ([]EmbeddingResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}}
	worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())
	worker.config.MaxBatchItems = 1
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := worker.Run(ctx, work)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		require.FailNow(t, "worker exited before provider started", "%v", err)
	}
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	assert.Equal(t, 1, provider.callCount())
	for _, item := range work {
		_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
			GenerationID: item.Claim.GenerationID, Owner: item.Candidate.Owner,
			ProposedRevision: item.Document.Revision, LeaseOwner: "successor",
			Now: time.Now().UTC(), LeaseDuration: time.Minute, SourceFence: item.Claim.SourceFence,
		})
		require.NoError(t, err)
		assert.True(t, acquired, "canceled work must be immediately reclaimable")
	}
}

func TestVisualWorkerErrorReleasesRemainingClaims(t *testing.T) {
	for _, tc := range []struct {
		name      string
		batchSize int
		bisect    bool
		publish   bool
	}{
		{name: "later batch", batchSize: 1},
		{name: "bisected batch", batchSize: 3, bisect: true},
		{name: "after publication", batchSize: 1, publish: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, _, work := workerFixture(t, 3)
			provider := &fakeVisualProvider{embed: func(_ context.Context, documents []DocumentInput) ([]EmbeddingResult, error) {
				if tc.publish && documents[0].Owner == work[0].Document.Owner {
					return []EmbeddingResult{{Owner: documents[0].Owner, Vector: []float32{1, 2}}}, nil
				}
				if tc.bisect && len(documents) > 1 {
					return nil, ErrProviderRejected
				}
				return nil, ErrProviderConfiguration
			}}
			worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())
			worker.config.MaxBatchItems = tc.batchSize
			result, err := worker.Run(t.Context(), work)
			require.ErrorIs(t, err, ErrProviderConfiguration)
			remaining := work
			if tc.publish {
				assert.Equal(t, int64(1), result.Published)
				publication, err := f.Store.GetVisualPublication(t.Context(), work[0].Claim.GenerationID, work[0].Candidate.Owner)
				require.NoError(t, err)
				assert.Equal(t, store.VisualPublicationCurrent, publication.State)
				remaining = work[1:]
			}
			for _, item := range remaining {
				_, acquired, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{
					GenerationID: item.Claim.GenerationID, Owner: item.Candidate.Owner,
					ProposedRevision: item.Document.Revision, LeaseOwner: "successor",
					Now: time.Now().UTC(), LeaseDuration: time.Minute, SourceFence: item.Claim.SourceFence,
				})
				require.NoError(t, err)
				assert.True(t, acquired, "work must be immediately reclaimable")
			}
		})
	}
}

func workerFixture(
	t *testing.T,
	count int,
) (*storetest.Fixture, store.VisualGeneration, []WorkItem) {
	t.Helper()
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	for index := range count {
		hash := strings.Repeat(string(rune('a'+index)), 64)
		testVisualCandidate(t, f, "worker-message-"+string(rune('a'+index)), hash)
	}
	reconciler := testReconciler(t, f, generation.ID,
		memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/worker-"+string(rune('a'+count)))
	result, err := reconciler.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, result.Work, count)
	return f, generation, result.Work
}

func newTestVisualWorker(
	t *testing.T,
	f *storetest.Fixture,
	provider Provider,
	backend Backend,
) *Worker {
	t.Helper()
	worker, err := NewWorker(f.Store, provider, backend, WorkerConfig{
		Dimension: 2, ProviderTimeout: time.Second,
		LeaseDuration: 2 * time.Second, RenewInterval: 100 * time.Millisecond,
		MaxBatchItems: 10,
	})
	require.NoError(t, err)
	return worker
}

var _ Provider = (*fakeVisualProvider)(nil)
var _ Backend = (*fakeVisualBackend)(nil)

func TestVisualWorkerBisectsRejectedBatchesSoValidNeighborsPublish(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f, _, work := workerFixture(t, 2)
	// The provider rejects any batch containing the first owner; the second
	// document is valid. A whole-batch terminal outcome would permanently
	// exclude it.
	badOwner := work[0].Candidate.Owner
	provider := &fakeVisualProvider{embed: func(_ context.Context, documents []DocumentInput) ([]EmbeddingResult, error) {
		for _, document := range documents {
			if document.Owner.MessageID == badOwner.MessageID {
				return nil, ErrProviderRejected
			}
		}
		results := make([]EmbeddingResult, len(documents))
		for index := range documents {
			results[index] = EmbeddingResult{Owner: documents[index].Owner, Vector: []float32{1, 2}}
		}
		return results, nil
	}}
	backend := newFakeVisualBackend()
	worker := newTestVisualWorker(t, f, provider, backend)

	result, err := worker.Run(t.Context(), work)
	require.NoError(err)
	assert.Equal(int64(1), result.Published, "the valid neighbor publishes")
	assert.Equal(int64(1), result.Terminal, "only the rejected singleton is terminal")
	assert.Equal(int64(2), result.Attempted,
		"provider bisection requests must not multiply final attachment outcomes")
	assert.Equal(int64(1), result.Succeeded)
	assert.Equal(int64(1), result.Failed)
	assert.Zero(result.Skipped)
	publication, err := f.Store.GetVisualPublication(t.Context(), work[0].Claim.GenerationID, badOwner)
	require.NoError(err)
	assert.Equal(OutcomeTerminal, publication.OutcomeKind)
}

func TestKitConfigurationFailureCanRecover(t *testing.T) {
	f, _, work := workerFixture(t, 2)
	ready := false
	provider := &fakeVisualProvider{embed: func(_ context.Context, documents []DocumentInput) ([]EmbeddingResult, error) {
		if !ready {
			return nil, ErrProviderConfiguration
		}
		results := make([]EmbeddingResult, len(documents))
		for i := range documents {
			results[i] = EmbeddingResult{Owner: documents[i].Owner, Vector: []float32{1, 2}}
		}
		return results, nil
	}}
	worker := newTestVisualWorker(t, f, provider, newFakeVisualBackend())
	result, err := worker.Run(t.Context(), work)
	require.ErrorIs(t, err, ErrProviderConfiguration)
	assert.Zero(t, result.Terminal)
	ready = true
	for i := range work {
		claim, ok, err := f.Store.ClaimVisualWork(t.Context(), store.VisualClaimRequest{GenerationID: work[i].Claim.GenerationID, Owner: work[i].Candidate.Owner, ProposedRevision: work[i].Document.Revision, LeaseOwner: "retry", Now: time.Now().UTC(), LeaseDuration: time.Minute, SourceFence: work[i].Claim.SourceFence})
		require.NoError(t, err)
		require.True(t, ok)
		work[i].Claim = claim
	}
	result, err = worker.Run(t.Context(), work)
	require.NoError(t, err)
	assert.Equal(t, int64(2), result.Published)
}
