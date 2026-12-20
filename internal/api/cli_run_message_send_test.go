package api

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/clirun"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
)

var messageSendArgs = []string{"message", "send", "--source-id=1", "--to=!chat:beeper.local", "--body=hi", "--operation-id=one"}

func postMessageSend(t *testing.T, srv *Server, request CLIRunRequest, agentSecret string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(request)
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/cli/run", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	if agentSecret == "" {
		srv.handleCLIRun(rec, req)
		return rec
	}
	req.Header.Set(apiprotocol.AgentTokenHeader, agentSecret)
	srv.Router().ServeHTTP(rec, req)
	return rec
}

func TestCLIRunMessageSendRequiresSendGrant(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	source := agentgrant.SourceRef{ID: 1, Type: "beeper", Identifier: "account", SenderKeys: []string{"account"}}
	stub := &stubSourceStore{src: &store.Source{ID: source.ID, SourceType: source.Type, Identifier: source.Identifier}}
	var forwarded []CLIRunRequest
	stub.runFunc = func(_ context.Context, req CLIRunRequest, _ func(CLIRunEvent) error) error {
		forwarded = append(forwarded, req)
		return nil
	}
	cfg := &config.Config{Server: config.ServerConfig{APIKey: "owner-key", AgentAccess: true}}
	srv := NewServerWithOptions(ServerOptions{Config: cfg, Store: stub, Logger: testLogger(), Scheduler: newMockScheduler()})
	srv.agentGrants = agentgrant.NewRegistry()
	_, draftSecret, _, err := srv.agentGrants.Issue("drafter", []agentgrant.Permission{agentgrant.PermissionDraftCreate}, []agentgrant.SourceRef{source}, time.Time{})
	require.NoError(err)
	_, sendSecret, grant, err := srv.agentGrants.Issue("sender", []agentgrant.Permission{agentgrant.PermissionMessageSend}, []agentgrant.SourceRef{source}, time.Time{})
	require.NoError(err)
	request := CLIRunRequest{Args: messageSendArgs}
	deny := func(req CLIRunRequest, secret, code string) {
		t.Helper()
		rec := postMessageSend(t, srv, req, secret)
		assert.Equal(http.StatusBadRequest, rec.Code)
		assert.Contains(rec.Body.String(), code)
	}
	deny(request, draftSecret, "command_not_allowed")
	for _, secret := range []string{"", sendSecret} {
		deny(CLIRunRequest{Args: messageSendArgs, Env: map[string]string{clirun.EnvBeeperToken: "token"}}, secret, "env_not_allowed")
	}
	for _, args := range [][]string{{"message", "send-more"}, {"agent-token", "issue"}, {"person", "set-delivery-policy"}, {"draft-compose", "--body=hi"}} {
		deny(CLIRunRequest{Args: args}, sendSecret, "command_not_allowed")
	}
	require.Empty(forwarded)
	for _, secret := range []string{"", sendSecret} {
		rec := postMessageSend(t, srv, request, secret)
		require.Equal(http.StatusOK, rec.Code, rec.Body.String())
	}
	require.Len(forwarded, 2)
	assert.Equal(messageSendArgs, forwarded[0].Args)
	assert.Nil(forwarded[0].Grant)
	assert.Equal(messageSendArgs, forwarded[1].Args)
	assert.Equal(&grant, forwarded[1].Grant)
}

func TestCLIRunMessageSendTakesTheOperationGate(t *testing.T) {
	body, err := json.Marshal(map[string]any{"args": messageSendArgs})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/cli/run", bytes.NewReader(body))
	label, skip, err := cliRunGateDecision(req, requestAuthentication{})
	require.NoError(t, err)
	assert.False(t, skip)
	assert.Equal(t, "msgvault message send", label)
}
