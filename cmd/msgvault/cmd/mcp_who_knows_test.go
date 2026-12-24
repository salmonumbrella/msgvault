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
	addPerson := func(address string, days ...int) int64 {
		t.Helper()
		for _, day := range days {
			id := f.PersistEmail(storetest.EmailSpec{
				From: address, To: []string{storetest.OwnerAddress}, Subject: subject,
				SentAt: time.Date(2025, time.January, day, 0, 0, 0, 0, time.UTC),
			})
			require.NoError(t, f.Store.UpsertFTS(id, subject, "", "", "", ""))
		}
		person, _, err := f.Store.CreatePersonFromParticipant(f.EnsureParticipant(address, "", "example.com"))
		require.NoError(t, err)
		return person.ID
	}
	// Days 0 and 32 fall just outside January. Only Alex has two January citations.
	addPerson("casey@example.test", 1)
	blair := addPerson("blair@example.test", 0, 15, 32)
	alex := addPerson("alex@example.test", 20, 25)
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
	require.Len(t, answer.People, 2)
	assert.Equal(t, alex, answer.People[0].PersonID)
	assert.Equal(t, blair, answer.People[1].PersonID)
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
