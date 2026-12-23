package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/emailtags"
)

type readHTTPStore struct {
	mockStore

	calls int
	fail  error
}

func (s *readHTTPStore) MarkMessageRead(_ context.Context, id int64, change emailtags.ReadChange, _ *agentgrant.Grant) (*emailtags.ReadResult, error) {
	s.calls++
	return &emailtags.ReadResult{MessageID: id, DryRun: change.DryRun}, s.fail
}
func TestMarkMessageReadRouteValidationAndGate(t *testing.T) {
	assertionsForTest := assert.New(t)
	st := &readHTTPStore{}
	gate := NewSerialOperationGate()
	srv := NewServerWithOptions(ServerOptions{Config: &config.Config{}, Store: st, Logger: testLogger(), OperationGate: gate})
	call := func(id, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/messages/"+id+"/read", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}
	for _, body := range []string{`{}`, `{"read":false,"all":true}`, `{"read":null}`, `{"read":true,"dry_run":null}`, `{"read":true,"all":null}`, `{"read":true,"all":"true"}`} {
		response := call("7", body)
		assertionsForTest.Equal(http.StatusBadRequest, response.Code, response.Body.String())
	}
	assertionsForTest.Equal(http.StatusBadRequest, call("0", `{"read":true}`).Code)
	assertionsForTest.Zero(st.calls)
	delegated := NewServerWithOptions(ServerOptions{Config: &config.Config{Server: config.ServerConfig{APIKey: "owner", AgentAccess: true}}, Store: st, Logger: testLogger()})
	t.Cleanup(delegated.agentGrants.Close)
	_, secret, _, err := delegated.agentGrants.Issue("reader", []agentgrant.Permission{agentgrant.PermissionMessageRead}, []agentgrant.SourceRef{{ID: 1, Type: "gmail", Identifier: "owner@example.test"}}, time.Time{})
	require.NoError(t, err)
	readOnly := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/messages/7/read", strings.NewReader(`{"read":true,"dry_run":true}`))
	readOnly.Header.Set(apiprotocol.AgentTokenHeader, secret)
	readOnly.Header.Set("Content-Type", "application/json")
	denied := httptest.NewRecorder()
	delegated.Router().ServeHTTP(denied, readOnly)
	assertionsForTest.Equal(http.StatusForbidden, denied.Code, denied.Body.String())
	assertionsForTest.Zero(st.calls)
	st.fail = emailtags.Failure("state_unsupported", "synthetic failure", nil, nil)
	response := call("7", `{"read":false}`)
	assertionsForTest.Equal(http.StatusNotImplemented, response.Code, response.Body.String())
	st.fail = nil
	release, ok := gate.BeginLabeledWorkContext(t.Context(), "sync")
	require.True(t, ok)
	defer release()
	write := call("7", `{"read":true}`)
	assertionsForTest.Equal(http.StatusOK, write.Code, write.Body.String())
}
