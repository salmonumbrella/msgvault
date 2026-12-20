package visual

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/vector"
)

func builtinReuseFixture(t *testing.T, first func(*http.Request)) (*storetest.Fixture, *Reconciler, func() *Worker, *atomic.Int64) {
	t.Helper()
	f := storetest.New(t)
	const fingerprint = "synthetic-builtin"
	g, err := f.Store.EnsureVisualGeneration(t.Context(), store.VisualGenerationSpec{Fingerprint: fingerprint, Model: vector.BuiltinVisualModel, Dimension: 1024})
	require.NoError(t, err)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), g.ID, fingerprint))
	for _, name := range []string{"one", "two"} {
		testVisualCandidate(t, f, name, strings.Repeat("a", 64))
	}
	r := testReconciler(t, f, g.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/builtin-reuse")
	r.config.ContextPolicy.ExcludeContext = true
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if respondBuiltinDiscovery(t, w, req) {
			return
		}
		if calls.Add(1) == 1 && first != nil {
			first(req)
		}
		embedding := make([]float32, 768)
		embedding[0] = 1
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": vector.BuiltinVisualModel, "data": []any{map[string]any{"embedding": embedding, "index": 0}}}))
	}))
	t.Cleanup(server.Close)
	backend := newFakeVisualBackend()
	worker := func() *Worker {
		p := NewBuiltinProvider(func(context.Context) (string, error) { return server.URL + "/v1", nil }, server.Client(), fingerprint)
		w, err := NewWorker(f.Store, p, backend, WorkerConfig{Dimension: 1024, ProviderTimeout: 10 * time.Second, LeaseDuration: time.Minute})
		require.NoError(t, err)
		return w
	}
	return f, r, worker, &calls
}

func TestBuiltinReuseConcurrentFollowerAndRestart(t *testing.T) {
	started := make(chan struct{})
	unblock := make(chan struct{})
	f, r, newWorker, calls := builtinReuseFixture(t, func(req *http.Request) {
		close(started)
		select {
		case <-unblock:
		case <-req.Context().Done():
		}
	})
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, page.Work, 2)
	producer := newWorker()
	done := make(chan error, 1)
	go func() {
		result, err := producer.Run(t.Context(), page.Work[:1])
		assert.EqualValues(t, 1, result.ProviderInputs)
		assert.EqualValues(t, 1, result.ProviderRequests)
		assert.EqualValues(t, 1, result.Published)
		done <- err
	}()
	select {
	case <-started:
	case err := <-done:
		require.FailNow(t, "producer exited early", "%v", err)
	}
	follower, err := newWorker().Run(t.Context(), page.Work[1:])
	close(unblock)
	require.NoError(t, <-done)
	require.NoError(t, err)
	assert.Zero(t, follower.Published)
	assert.Zero(t, follower.ProviderInputs)
	assert.Zero(t, follower.CacheHits)

	// The losing owner must be discoverable without another source change.
	ids, err := f.Store.ListDueVisualWaiterMessageIDs(t.Context(), r.config.GenerationID, r.config.Now(), nil, nil, 10)
	require.NoError(t, err)
	require.Equal(t, []int64{page.Work[1].Claim.Owner.MessageID}, ids)
	resume := func() WorkerResult {
		t.Helper()
		next, err := r.FullReconcile(t.Context())
		require.NoError(t, err)
		result, err := newWorker().Run(t.Context(), next.Work)
		require.NoError(t, err)
		return result
	}
	assert.EqualValues(t, 1, resume().CacheHits)
	noop := resume()
	assert.Zero(t, noop.CacheHits)
	assert.Zero(t, noop.ProviderInputs)
	testVisualCandidate(t, f, "three", strings.Repeat("a", 64))
	restarted := resume()
	assert.EqualValues(t, 1, restarted.CacheHits)
	assert.Zero(t, restarted.ProviderInputs)
	assert.EqualValues(t, 1, restarted.Published)
	assert.EqualValues(t, 1, calls.Load())
}

func TestBuiltinFailedPublicationDoesNotRetainSuccessfulInference(t *testing.T) {
	_, r, newWorker, calls := builtinReuseFixture(t, nil)
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, page.Work, 2)
	w := newWorker()
	backend := w.backend.(*fakeVisualBackend)
	backend.putErr = errors.New("synthetic write failure")
	_, err = w.Run(t.Context(), page.Work[:1])
	require.ErrorIs(t, err, backend.putErr)
	backend.putErr = nil
	result, err := newWorker().Run(t.Context(), page.Work[1:])
	require.NoError(t, err)
	assert.EqualValues(t, 1, result.Published)
	assert.Zero(t, result.CacheHits)
	assert.EqualValues(t, 2, calls.Load())
}

func TestVoyagePreparedIdentityIncludesOrderedContextWithoutReuse(t *testing.T) {
	server := httptest.NewTLSServer(echoVectors(t))
	t.Cleanup(server.Close)
	p := newServerProvider(t, server, DefaultMediaPolicy())
	key := func(doc DocumentInput) string {
		prepared, err := p.prepareDocuments(t.Context(), []DocumentInput{doc})
		require.NoError(t, err)
		id, err := preparedIdentity(prepared, 1024)
		require.NoError(t, err)
		require.Empty(t, id.model)
		require.NotEmpty(t, id.key)
		return id.key
	}
	first := key(testDocument(t, 1, "first"))
	assert.Equal(t, first, key(testDocument(t, 2, "first")))
	assert.NotEqual(t, first, key(testDocument(t, 1, "second")))
	reordered := testDocument(t, 1, "first")
	reordered.Parts[0], reordered.Parts[1] = reordered.Parts[1], reordered.Parts[0]
	assert.NotEqual(t, first, key(reordered))
}

func TestHostedKitCountsTransportRetriesWithoutReusingAliases(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			// Kit only retries a local Kennembed backpressure response by default.
			w.Header().Set("Server", "kennembed")
			w.Header().Set("Retry-After", "1")
			http.Error(w, "retry", http.StatusTooManyRequests)
			return
		}
		_, err := w.Write([]byte(`{"data":[{"index":0,"embedding":[3,4]}]}`))
		assert.NoError(t, err)
	}))
	t.Cleanup(server.Close)
	f, _, work := workerFixture(t, 2)
	for i := range work {
		parts := work[i].Document.Parts
		work[i].Document.Parts = parts[len(parts)-1:]
	}
	provider, err := NewKitProvider("kit", server.URL+"/v1", "gemini-embedding-2", 2, "", server.Client(), "generation")
	require.NoError(t, err)
	w, err := NewWorker(f.Store, provider, newFakeVisualBackend(), WorkerConfig{Dimension: 2, ProviderTimeout: 10 * time.Second, LeaseDuration: time.Minute})
	require.NoError(t, err)
	result, err := w.Run(t.Context(), work)
	require.NoError(t, err)
	assert.EqualValues(t, 2, result.Published)
	assert.Zero(t, result.CacheHits)
	assert.EqualValues(t, 3, calls.Load())
	assert.Equal(t, calls.Load(), result.ProviderInputs)
	assert.Equal(t, calls.Load(), result.ProviderRequests)
	assert.False(t, result.ProviderInputsUnknown)
}

func TestBuiltinReuseDoesNotCrossGenerations(t *testing.T) {
	f, r, newWorker, calls := builtinReuseFixture(t, nil)
	index := func(r *Reconciler) {
		t.Helper()
		page, err := r.FullReconcile(t.Context())
		require.NoError(t, err)
		require.Len(t, page.Work, 2)
		result, err := newWorker().Run(t.Context(), page.Work)
		require.NoError(t, err)
		assert.EqualValues(t, 1, result.ProviderInputs)
		assert.EqualValues(t, 1, result.CacheHits)
	}
	index(r)
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Empty(t, page.Work)
	_, err = r.Activate(t.Context())
	require.NoError(t, err)
	changed, err := f.Store.EnsureVisualGeneration(t.Context(), store.VisualGenerationSpec{Fingerprint: "new-generation", Model: vector.BuiltinVisualModel, Dimension: 1024})
	require.NoError(t, err)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), changed.ID, "synthetic-builtin"))
	next := testReconciler(t, f, changed.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/new-generation")
	next.config.ContextPolicy.ExcludeContext = true
	index(next)
	assert.EqualValues(t, 2, calls.Load())
}

func TestBuiltinCacheHitRechecksSourceAtPublication(t *testing.T) {
	f, r, newWorker, calls := builtinReuseFixture(t, nil)
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, page.Work, 2)
	w := newWorker()
	result, err := w.Run(t.Context(), page.Work[:1])
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Published)
	backend := w.backend.(*fakeVisualBackend)
	owner := page.Work[1].Claim.Owner
	backend.putPublication = func(VectorToken) {
		_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind("UPDATE messages SET subject=? WHERE id=?"), "changed while writing a hit", owner.MessageID)
		require.NoError(t, err)
	}
	result, err = w.Run(t.Context(), page.Work[1:])
	require.NoError(t, err)
	assert.EqualValues(t, 1, result.Obsolete)
	assert.Zero(t, result.CacheHits)
	assert.Zero(t, result.Published)
	assert.EqualValues(t, 1, calls.Load())
	assert.Len(t, backend.vectors, 1)
}

func TestBuiltinCanceledBackendWriteDoesNotPublishOrStrandProducer(t *testing.T) {
	_, r, newWorker, calls := builtinReuseFixture(t, nil)
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, page.Work, 2)
	w := newWorker()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	backend := w.backend.(*fakeVisualBackend)
	backend.putPublication = func(VectorToken) { cancel() }
	result, err := w.Run(ctx, page.Work[:1])
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, result.Published)
	assert.Empty(t, backend.vectors)
	backend.putPublication = nil
	result, err = w.Run(t.Context(), page.Work[1:])
	require.NoError(t, err)
	assert.EqualValues(t, 1, result.Published)
	assert.EqualValues(t, 2, calls.Load())
}
