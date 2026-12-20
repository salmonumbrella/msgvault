package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/vector"
)

type failingSearchMetadataStore struct{ *mockStore }

func (s *failingSearchMetadataStore) GetSearchMetadata(_ context.Context, ids []int64, _ *search.Query, opts store.SearchMetadataOptions) (map[int64]store.SearchMetadata, error) {
	if !opts.IncludeParticipants {
		return nil, errors.New("attachment lookup failed")
	}
	partial := map[int64]store.SearchMetadata{
		ids[0]: {Participants: []store.SearchParticipant{{Role: "from", ParticipantID: 17}}},
	}
	return partial, errors.New("participant scan failed")
}

func TestHandleSearch_HybridPartialParticipants(t *testing.T) {
	st := &failingSearchMetadataStore{&mockStore{messages: []APIMessage{{ID: 1, Subject: "Budget"}}}}
	backend := &fusingFakeVectorBackend{
		fakeVectorBackend: &fakeVectorBackend{},
		fusedHits:         []vector.FusedHit{{MessageID: 1, RRFScore: 0.032, BM25Score: 5.5, VectorScore: 0.91}},
	}
	srv := newReadyAutoSearchServer(t, st, backend, nil, vector.Config{Enabled: true, Embeddings: vector.EmbeddingsConfig{Model: "fake", Dimension: 4}})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	const path = "/api/v1/search?q=budget&mode=hybrid"
	w := doGet(t.Context(), srv, path)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Budget")
	w = doGet(t.Context(), srv, path+"&include_participants=true")
	require.Equal(t, http.StatusInternalServerError, w.Code, w.Body.String())
	assert.Equal(t, "search_failed", decodeErrorEnvelope(t, w).Error)
	assert.NotContains(t, w.Body.String(), `"results"`)
}

type recordingSearchMetadataStore struct {
	*store.Store

	calls []store.SearchMetadataOptions
}

func (s *recordingSearchMetadataStore) GetSearchMetadata(ctx context.Context, ids []int64, q *search.Query, opts store.SearchMetadataOptions) (map[int64]store.SearchMetadata, error) {
	s.calls = append(s.calls, opts)
	return s.Store.GetSearchMetadata(ctx, ids, q, opts)
}

func TestCLISearchParticipantOptions(t *testing.T) {
	st := testutil.NewTestStore(t)
	_, id, err := testutil.CreateIndexedSourceMessage(t.Context(), st, "archive@example.org", "message-1", "Plan", "needle context")
	require.NoError(t, err)
	require.NoError(t, st.UpsertAttachment(t.Context(), id, "plan.pdf", "application/pdf", "synthetic", "", 10))
	peer, err := st.EnsureParticipant("alex@example.org", "Alex", "example.org")
	require.NoError(t, err)
	require.NoError(t, st.ReplaceMessageRecipients(id, "from", []int64{peer}, nil))
	recording := &recordingSearchMetadataStore{Store: st}
	srv := NewServerWithOptions(ServerOptions{Config: &config.Config{}, Store: recording, Engine: query.NewEngine(st.DB(), st.IsPostgreSQL()), Logger: testLogger()})
	// Cleanup runs after t.Context() is canceled.
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	for _, tc := range []struct {
		params              string
		status              int
		names, participants bool
	}{
		{"include_snippet=true", http.StatusOK, true, false},
		{"include_snippet=1&include_participants=true", http.StatusOK, true, true},
		{"include_snippet=false", http.StatusOK, false, false},
		{"include_participants=true", http.StatusOK, false, true},
		{"include_participants=invalid", http.StatusBadRequest, false, false},
	} {
		t.Run(tc.params, func(t *testing.T) {
			recording.calls = nil
			w := doGet(t.Context(), srv, "/api/v1/cli/search?q=needle&"+tc.params)
			require.Equal(t, tc.status, w.Code, w.Body.String())
			if !tc.names && !tc.participants {
				assert.Empty(t, recording.calls)
			} else {
				assert.Equal(t, []store.SearchMetadataOptions{{IncludeSnippet: tc.names, IncludeParticipants: tc.participants}}, recording.calls)
			}
			if tc.status != http.StatusOK {
				return
			}
			var response struct {
				Results []struct {
					AttachmentNames []string                  `json:"attachment_names"`
					Participants    []store.SearchParticipant `json:"participants"`
				} `json:"results"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
			require.Len(t, response.Results, 1)
			hit := response.Results[0]
			if tc.names {
				assert.Equal(t, []string{"plan.pdf"}, hit.AttachmentNames)
			} else {
				assert.Empty(t, hit.AttachmentNames)
			}
			if tc.participants {
				require.Len(t, hit.Participants, 1)
				assert.Equal(t, peer, hit.Participants[0].ParticipantID)
			} else {
				assert.Empty(t, hit.Participants)
			}
		})
	}
}
