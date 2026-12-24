package cmd

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestMCPWhoKnowsMatchesCommand(t *testing.T) {
	f := storetest.New(t)
	const subject = "Orchids in winter"
	id := f.PersistEmail(storetest.EmailSpec{From: "alex@example.test", To: []string{storetest.OwnerAddress}, Subject: subject, Body: "Keep the roots dry.", SentAt: time.Date(2025, 1, 10, 0, 0, 0, 0, time.UTC)})
	require.NoError(t, f.Store.UpsertFTS(id, subject, "Keep the roots dry.", "", "", ""))
	_, _, err := f.Store.CreatePersonFromParticipant(f.EnsureParticipant("alex@example.test", "", "example.com"))
	require.NoError(t, err)
	cfg := config.NewDefaultConfig()
	cfg.Data.DataDir = t.TempDir()
	engine := query.NewEngine(f.Store.DB(), f.Store.IsPostgreSQL())
	t.Cleanup(func() { _ = engine.Close() })
	backend := sourceOperationFixture(t, api.NewServerWithOptions(api.ServerOptions{Config: cfg, Store: &storeAPIAdapter{store: f.Store}, Engine: engine, Logger: testDiscardLogger()}))
	session := loopOperationMCPSession(t, backend, nil, nil)
	ctx := withStoreResolverConfig(t, &config.Config{Remote: config.RemoteConfig{URL: backend.client.BaseURL(), AllowInsecure: true}})
	compare := func(topic string) api.WhoKnowsResponse {
		t.Helper()
		// A fixed upper bound keeps recency scores identical across requests.
		cmd := newPersonWhoKnowsCommand()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetArgs([]string{topic, "--json", "--after", "2025-01-01", "--before", "2025-02-01", "--limit", "2", "--evidence", "1"})
		require.NoError(t, cmd.ExecuteContext(ctx))
		result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "find_who_knows", Arguments: map[string]any{"topic": topic, "after": "2025-01-01", "before": "2025-02-01", "limit": 2, "evidence": 1}})
		require.NoError(t, err)
		require.False(t, result.IsError, "%+v", result.Content)
		data, err := json.Marshal(result.StructuredContent)
		require.NoError(t, err)
		assert.JSONEq(t, out.String(), string(data))
		var answer api.WhoKnowsResponse
		require.NoError(t, json.Unmarshal(data, &answer))
		return answer
	}
	answer := compare("orchids")
	require.Len(t, answer.People, 1)
	require.Len(t, answer.People[0].Citations, 1)
	citation := answer.People[0].Citations[0]
	msg, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "get_message", Arguments: map[string]any{"id": citation.MessageID}})
	require.NoError(t, err)
	assert.Equal(t, subject, loopToolOutput[map[string]any](t, msg)["subject"])
	empty := compare("volcanoes")
	assert.Empty(t, empty.People)
	assert.Empty(t, empty.UnsavedContacts)
	if !f.Store.IsPostgreSQL() {
		_, err = f.Store.DB().ExecContext(t.Context(), "DROP TABLE messages_fts")
		require.NoError(t, err)
		assert.Contains(t, compare("orchids").Limits, api.WhoKnowsLimitPartialIndex)
	}
}
