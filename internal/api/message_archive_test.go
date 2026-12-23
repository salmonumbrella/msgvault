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

type archiveHTTPStore struct {
	mockStore

	calls int
	fail  error
}

func (s *archiveHTTPStore) ArchiveMessage(ctx context.Context, id int64, change emailtags.ArchiveChange, _ *agentgrant.Grant, acquire func(context.Context) (func(), error)) (*emailtags.ArchiveResult, error) {
	if !change.DryRun {
		release, err := acquire(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	s.calls++
	return &emailtags.ArchiveResult{MessageID: id, Archived: *change.Archived, DryRun: change.DryRun}, s.fail
}

func (s *archiveHTTPStore) MarkMessageRead(_ context.Context, id int64, change emailtags.ReadChange, _ *agentgrant.Grant) (*emailtags.ReadResult, error) {
	s.calls++
	return &emailtags.ReadResult{MessageID: id, DryRun: change.DryRun}, s.fail
}

func TestArchiveMessageRouteValidationAndGate(t *testing.T) {
	assertionsForTest := assert.New(t) //nolint:paralleltest // swaps the gate wait bound
	old := operationGateWaitLimit
	operationGateWaitLimit = 20 * time.Millisecond
	t.Cleanup(func() { operationGateWaitLimit = old })
	st := &archiveHTTPStore{}
	gate := NewSerialOperationGate()
	srv := NewServerWithOptions(ServerOptions{
		Config: &config.Config{Server: config.ServerConfig{APIKey: "owner", AgentAccess: true}},
		Store:  st, Logger: testLogger(), OperationGate: gate,
	})
	t.Cleanup(srv.agentGrants.Close)
	_, secret, _, err := srv.agentGrants.Issue("reader", []agentgrant.Permission{agentgrant.PermissionMessageRead}, []agentgrant.SourceRef{{ID: 1, Type: "gmail", Identifier: "owner@example.test"}}, time.Time{})
	require.NoError(t, err)
	call := func(path, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/messages/"+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token == "" {
			req.Header.Set("Authorization", "Bearer owner")
		} else {
			req.Header.Set(apiprotocol.AgentTokenHeader, token)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}
	for _, tc := range []struct {
		action, preview, write, failure string
		invalid                         []string
	}{
		{
			action: "archive", preview: `{"archived":true,"dry_run":true}`, write: `{"archived":false}`, failure: "archive_unsupported",
			invalid: []string{`{}`, `{"archived":null}`, `{"archived":true,"dry_run":null}`, `{"archived":true,"whole_chat":null}`, `{"archived":true,"whole_chat":"true"}`},
		},
		{
			action: "read", preview: `{"read":true,"dry_run":true}`, write: `{"read":false}`, failure: "state_unsupported",
			invalid: []string{`{}`, `{"read":false,"all":true}`, `{"read":true,"all":null}`},
		},
	} {
		path := "7/" + tc.action
		calls := st.calls
		for _, body := range tc.invalid {
			response := call(path, body, "")
			assertionsForTest.Equal(http.StatusBadRequest, response.Code, "%s %s: %s", path, body, response.Body.String())
		}
		assertionsForTest.Equal(http.StatusBadRequest, call("0/"+tc.action, tc.write, "").Code)
		denied := call(path, tc.preview, secret)
		assertionsForTest.Equal(http.StatusForbidden, denied.Code, denied.Body.String())
		assertionsForTest.Equal(calls, st.calls)
		st.fail = emailtags.Failure(tc.failure, "synthetic failure", nil, nil)
		response := call(path, tc.write, "")
		assertionsForTest.Equal(http.StatusNotImplemented, response.Code, response.Body.String())
		st.fail = nil
	}
	release, ok := gate.BeginLabeledWorkContext(t.Context(), "sync")
	require.True(t, ok)
	defer release()
	preview := call("7/archive", `{"archived":true,"dry_run":true}`, "")
	assertionsForTest.Equal(http.StatusOK, preview.Code, preview.Body.String())
	archive := call("7/archive", `{"archived":true}`, "")
	assertionsForTest.Equal(http.StatusServiceUnavailable, archive.Code, archive.Body.String())
	read := call("7/read", `{"read":true}`, "")
	assertionsForTest.Equal(http.StatusOK, read.Code, read.Body.String())
}
