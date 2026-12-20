package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/emailtags"
)

type actionHTTPStore struct {
	mockStore

	queries []emailtags.ActionQuery
}

func (s *actionHTTPStore) ListProviderActions(_ context.Context, q emailtags.ActionQuery, _ *agentgrant.Grant) (*emailtags.ActionList, error) {
	s.queries = append(s.queries, q)
	return &emailtags.ActionList{Actions: []emailtags.Receipt{}}, nil
}

func TestProviderActionRoute(t *testing.T) {
	s := &actionHTTPStore{}
	server := NewServerWithOptions(ServerOptions{Config: &config.Config{}, Store: s, Logger: testLogger()})
	t.Cleanup(func() { require.NoError(t, server.Shutdown(context.WithoutCancel(t.Context()))) })
	call := func(query string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/provider-actions?"+query, nil)
		w := httptest.NewRecorder()
		server.Router().ServeHTTP(w, r)
		return w
	}
	for _, query := range []string{"", "failed=false", "message_id=0", "message_id=-1", "failed=yes", "message_id=2&limit=0", "message_id=2&limit=101", "failed=true&offset=-1", "failed=true&offset=1000001", "action_key=%20", "failed=true&unknown=true", "message_id=1&message_id=2", "message_id=42&action_key=50%"} {
		w := call(query)
		assert.Contains(t, w.Body.String(), "invalid_request")
		assert.Equal(t, http.StatusBadRequest, w.Code, "%q: %s", query, w.Body.String())
	}
	assert.Empty(t, s.queries)
	w := call("message_id=17&failed=true&offset=3&action_key=step")
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"actions":[]}`, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	assert.Equal(t, []emailtags.ActionQuery{{MessageID: 17, Key: "step", Failed: true, Offset: 3, Limit: 50}}, s.queries)
}
