package visual

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"go.kenn.io/msgvault/internal/testutil/visualtest"
	"go.kenn.io/msgvault/internal/vector"
)

func builtinReuseFixture(t *testing.T, first func(*http.Request), names ...string) (*storetest.Fixture, *Reconciler, func() *Worker, *atomic.Int64) {
	t.Helper()
	f := storetest.New(t)
	const fingerprint = "synthetic-builtin"
	g, err := f.Store.EnsureVisualGeneration(t.Context(), store.VisualGenerationSpec{Fingerprint: fingerprint, Model: vector.BuiltinVisualModel, Dimension: 1024})
	require.NoError(t, err)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), g.ID, fingerprint))
	if len(names) == 0 {
		names = []string{"one", "two"}
	}
	for _, name := range names {
		testVisualCandidate(t, f, name, strings.Repeat("a", 64))
	}
	r := testReconciler(t, f, g.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/builtin-reuse")
	r.config.ContextPolicy.ExcludeContext = true
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if visualtest.RespondBuiltinDiscovery(t, w, req) {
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
	r.config.PageSize = 20
	for i := 2; i < 20; i++ {
		testVisualCandidate(t, f, fmt.Sprintf("copy-%d", i), strings.Repeat("a", 64))
	}
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, page.Work, 20)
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

	// All followers must be discoverable without another source change.
	due, err := f.Store.ListDueVisualWaiters(t.Context(), r.config.GenerationID, r.config.Now(), nil, nil, 20)
	require.NoError(t, err)
	var waiting []store.VisualOwner
	for _, item := range page.Work[1:] {
		waiting = append(waiting, item.Claim.Owner)
	}
	require.ElementsMatch(t, waiting, due)
	resume := func() WorkerResult {
		t.Helper()
		next, err := r.FullReconcile(t.Context())
		require.NoError(t, err)
		result, err := newWorker().Run(t.Context(), next.Work)
		require.NoError(t, err)
		return result
	}
	resumed := resume()
	assert.EqualValues(t, 19, resumed.CacheHits)
	assert.EqualValues(t, 19, resumed.Published)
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
	for _, tc := range []struct {
		name    string
		wantErr error
	}{
		{"backend error", errors.New("synthetic write failure")},
		{"canceled after write", context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, r, newWorker, calls := builtinReuseFixture(t, nil)
			page, err := r.FullReconcile(t.Context())
			require.NoError(t, err)
			require.Len(t, page.Work, 2)
			w := newWorker()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			backend, ok := w.backend.(*fakeVisualBackend)
			require.True(t, ok)
			if errors.Is(tc.wantErr, context.Canceled) {
				backend.putPublication = func(VectorToken) { cancel() }
			} else {
				backend.putErr = tc.wantErr
			}
			result, err := w.Run(ctx, page.Work[:1])
			require.ErrorIs(t, err, tc.wantErr)
			assert.Zero(t, result.Published)
			assert.Empty(t, backend.vectors)
			backend.putErr = nil
			backend.putPublication = nil
			result, err = newWorker().Run(t.Context(), page.Work[1:])
			require.NoError(t, err)
			assert.EqualValues(t, 1, result.Published)
			assert.Zero(t, result.CacheHits)
			assert.EqualValues(t, 2, calls.Load())
		})
	}
}

func TestVoyagePreparedIdentityIncludesOrderedContextWithoutReuse(t *testing.T) {
	server := httptest.NewTLSServer(echoVectors(t))
	t.Cleanup(server.Close)
	p := newServerProvider(t, server, DefaultMediaPolicy())
	key := func(doc DocumentInput) string {
		prepared, err := p.prepareDocuments(t.Context(), []DocumentInput{doc})
		require.NoError(t, err)
		id, err := preparedIdentity(prepared, 0, 1024)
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

	prepared, err := p.prepareDocuments(t.Context(), []DocumentInput{testDocument(t, 1, "first")})
	require.NoError(t, err)
	docs, ok := prepared.(*preparedVoyageDocuments)
	require.True(t, ok)
	docs.inputs[0].Parts[1].Media.Metadata.Width++
	changed, err := preparedIdentity(docs, 0, 1024)
	require.NoError(t, err)
	assert.NotEqual(t, first, changed.key, "transport metadata contributes to the input key")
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
	backend, ok := w.backend.(*fakeVisualBackend)
	require.True(t, ok)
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

// This fixture owns an immutable test deployment and uses the real Voyage
// serializer and transport. Hosted Voyage itself cannot attest a revision.
type pinnedContextProvider struct{ *VoyageProvider }
type pinnedContextDocuments struct{ *preparedVoyageDocuments }

func (*pinnedContextDocuments) verifiedModelRevision() string {
	return "test-context-deployment@revision-1"
}

func (p pinnedContextProvider) prepareDocuments(ctx context.Context, docs []DocumentInput) (preparedDocuments, error) {
	prepared, err := p.VoyageProvider.prepareDocuments(ctx, docs)
	if err != nil {
		return nil, err
	}
	voyageDocs, ok := prepared.(*preparedVoyageDocuments)
	if !ok {
		return nil, errors.New("unexpected prepared context input")
	}
	return &pinnedContextDocuments{voyageDocs}, nil
}

func contextWork(t *testing.T, provider *VoyageProvider, count int) (*storetest.Fixture, []WorkItem) {
	t.Helper()
	f := storetest.New(t)
	generation := testVisualGeneration(t, f)
	require.NoError(t, f.Store.ConsentVisualGeneration(t.Context(), generation.ID, provider.PolicyFingerprint()))
	for i := range count {
		id := testVisualCandidate(t, f, fmt.Sprintf("context-%d", i), strings.Repeat("b", 64))
		_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind("UPDATE messages SET subject=? WHERE id=?"), fmt.Sprintf("caption %d", i%2), id)
		require.NoError(t, err)
	}
	r := testReconciler(t, f, generation.ID, memoryOpener{data: encodedPNG(t, 2, 2)}, "visual-test/context")
	r.config.PageSize = count
	page, err := r.FullReconcile(t.Context())
	require.NoError(t, err)
	require.Len(t, page.Work, count)
	return f, page.Work
}

func TestVerifiedContextRevisionReusesOnlyIdenticalCaptions(t *testing.T) {
	var calls atomic.Int64
	echo := echoVectors(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		echo(w, r)
	}))
	t.Cleanup(server.Close)
	provider := newServerProvider(t, server, DefaultMediaPolicy())
	f, work := contextWork(t, provider, 20)
	worker, err := NewWorker(f.Store, pinnedContextProvider{provider}, newFakeVisualBackend(), WorkerConfig{Dimension: 1024, ProviderTimeout: 5 * time.Second, LeaseDuration: time.Minute})
	require.NoError(t, err)
	result, err := worker.Run(t.Context(), work)
	require.NoError(t, err)
	assert.EqualValues(t, 20, result.Published)
	assert.EqualValues(t, 18, result.CacheHits)
	assert.EqualValues(t, 2, result.ProviderInputs)
	assert.EqualValues(t, 2, calls.Load())
	assert.EqualValues(t, 22, result.Usage.TotalTokens)
}

func TestVoyageCountsAuthorizedBatchRetriesAndSplits(t *testing.T) {
	var calls, inputs atomic.Int64
	echo := echoVectors(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		var request struct {
			Inputs []json.RawMessage `json:"inputs"`
		}
		if !assert.NoError(t, json.Unmarshal(body, &request)) {
			return
		}
		inputs.Add(int64(len(request.Inputs)))
		switch calls.Add(1) {
		case 1:
			assert.Len(t, request.Inputs, 2)
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			assert.Len(t, request.Inputs, 2)
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		default:
			assert.Len(t, request.Inputs, 1)
			r.Body = io.NopCloser(bytes.NewReader(body))
			echo(w, r)
		}
	}))
	t.Cleanup(server.Close)
	provider := newServerProvider(t, server, DefaultMediaPolicy())
	f, work := contextWork(t, provider, 2)
	worker, err := NewWorker(f.Store, provider, newFakeVisualBackend(), WorkerConfig{Dimension: 1024, ProviderTimeout: 5 * time.Second, LeaseDuration: time.Minute, MaxBatchItems: 2})
	require.NoError(t, err)
	result, err := worker.Run(t.Context(), work)
	require.NoError(t, err)
	assert.EqualValues(t, 2, result.Published)
	assert.Zero(t, result.CacheHits)
	assert.EqualValues(t, 4, calls.Load())
	assert.EqualValues(t, 6, inputs.Load())
	assert.Equal(t, calls.Load(), result.ProviderRequests)
	assert.Equal(t, inputs.Load(), result.ProviderInputs)
	assert.EqualValues(t, 22, result.Usage.TotalTokens)
}
