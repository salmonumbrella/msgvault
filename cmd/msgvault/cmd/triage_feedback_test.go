package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func triageTestDaemon(t *testing.T) (*storetest.Fixture, string) {
	t.Helper()
	f := storetest.New(t)
	cfg := &config.Config{HomeDir: t.TempDir()}
	cfg.Data.DataDir = t.TempDir()
	server := api.NewServer(cfg, &storeAPIAdapter{store: f.Store}, nil, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { require.NoError(t, server.Shutdown(context.WithoutCancel(t.Context()))) })
	daemon := httptest.NewServer(server.Router())
	t.Cleanup(daemon.Close)
	return f, daemon.URL
}

func triageCLI(t *testing.T, url string) func(...string) string {
	t.Helper()
	ctx := configureRemoteDaemonForTest(t, url)
	var runBinary func(...string) string
	if binary := os.Getenv("MSGVAULT_E2E_BINARY"); binary != "" {
		_, runBinary = remoteCLIForTest(t, binary, url)
	}
	return func(args ...string) string {
		t.Helper()
		if runBinary != nil {
			return runBinary(append([]string{"triage-feedback"}, args...)...)
		}
		command := newTriageFeedbackCommand()
		var out bytes.Buffer
		command.SetOut(&out)
		command.SetErr(&out)
		command.SetArgs(args)
		require.NoError(t, command.ExecuteContext(ctx), out.String())
		return out.String()
	}
}

func TestPriorContactThroughDaemon(t *testing.T) {
	f, url := triageTestDaemon(t)
	run := triageCLI(t, url)
	id := f.CreateMessage("synthetic")
	key := strconv.FormatInt(id, 10)
	assert.Contains(t, run("status", key), "not evaluated")
	var result store.MessageUnsolicited
	require.NoError(t, json.Unmarshal([]byte(run("evaluate", key, "--automated-outreach-rule", "--json")), &result))
	assert.True(t, result.Evaluated)
	assert.True(t, result.AutomatedOutreachRule)
	assert.Equal(t, id, result.MessageID)
	assert.Equal(t, "fail_open", result.Reason)
	assert.Contains(t, run("status", key), "not_unsolicited (fail_open)")
	ctx := withStoreResolverConfig(t, &config.Config{HomeDir: t.TempDir(), Data: config.DataConfig{DataDir: t.TempDir()}, Remote: config.RemoteConfig{URL: url, AllowInsecure: true}})
	session := mcpDraftTestSession(ctx, t)
	names := mcpDraftToolNames(t, session)
	require.Contains(t, names, "get_unsolicited_status")
	assert.NotContains(t, names, "evaluate_message_unsolicited")
	call, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "get_unsolicited_status", Arguments: map[string]any{"message_id": id}})
	require.NoError(t, err)
	require.False(t, call.IsError, "%v", call.Content)
	content, ok := call.StructuredContent.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "fail_open", content["reason"])
	after, err := f.Store.MessageUnsolicitedContext(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, &result, after)
}

func TestTriageFeedbackThroughDaemonAdapter(t *testing.T) {
	f, url := triageTestDaemon(t)
	ctx := t.Context()
	run := triageCLI(t, url)
	output := run("add", "--identifier-type", "email", "--identifier", "user0@example.com", "--category", "Updates",
		"--conversation-id", strconv.FormatInt(f.ConvID, 10), "--json")
	var first store.TriageFeedback
	require.NoError(t, json.Unmarshal([]byte(output), &first))
	assert.Equal(t, "human", first.Source)
	assert.Equal(t, &f.ConvID, first.ConversationID)

	// Seed the remaining corrections needed to render rollback history.
	for i := range 9 {
		_, err := f.Store.RecordTriageFeedbackContext(ctx, store.TriageFeedbackInput{
			Source: "human", IdentifierType: "email", Identifier: "user1@example.com", Category: "updates",
			Batch: i == 8,
		})
		require.NoError(t, err)
	}
	assert.Regexp(t, `rolled_back\s+true\s+updates\s+email:user1@example.com`, run("list", "--category", "updates"))
	args := []string{"list", "--category", "updates", "--identifier-type", "email", "--identifier", "user0@example.com"}
	history := run(args...)
	assert.Contains(t, history, "rolled_back")
	assert.Contains(t, history, "by 10 at")
	assert.NotContains(t, history, "user1@example.com")
	var restored store.TriageFeedback
	require.NoError(t, json.Unmarshal([]byte(run("reconfirm", strconv.FormatInt(first.ID, 10), "--json")), &restored))
	assert.Equal(t, &first.ID, restored.ReconfirmsID)
	assert.Contains(t, run(args...), "active")
	assert.Contains(t, run("remove", strconv.FormatInt(restored.ID, 10)), "Removed exclusion")
	assert.NotContains(t, run(args...), "active")
	assert.Contains(t, run("add", "--identifier-type", "telegram", "--identifier", "test-user", "--category", "other", "--batch"), "batch")
	assert.Contains(t, run("add", "--category", "unsolicited", "--identifier-type", "domain", "--identifier", "vendor.example.test", "--note", "Known vendor"), "Known vendor")
	assert.Contains(t, run("list", "--category", "unsolicited"), "Known vendor")
}

func TestTriageFeedbackWriteErrors(t *testing.T) {
	f, url := triageTestDaemon(t)
	ctx := configureRemoteDaemonForTest(t, url)
	add := func(writes int) string {
		t.Helper()
		out := &errAfterNWriter{n: writes}
		cmd := newTriageFeedbackCommand()
		cmd.SetOut(out)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		cmd.SetArgs([]string{"add", "--identifier-type", "email", "--identifier", "ann@example.com", "--category", "updates"})
		require.ErrorContains(t, cmd.ExecuteContext(ctx), "simulated output failure")
		return out.buf.String()
	}
	// The first correction commits even though its confirmation cannot be written.
	assert.Empty(t, add(0))
	for range 8 {
		_, err := f.Store.RecordTriageFeedbackContext(ctx, store.TriageFeedbackInput{
			Source: "human", IdentifierType: "email", Identifier: "ann@example.com", Category: "updates",
		})
		require.NoError(t, err)
	}
	// The tenth confirmation succeeds, then the rollback IDs fail to print.
	assert.Contains(t, add(1), "sweep")
}

func TestTriageFeedbackInvalidArguments(t *testing.T) {
	cmd := newTriageFeedbackCommand()
	cmd.SetArgs([]string{"status", "1", "--automated-outreach-rule"})
	cmd.SilenceUsage, cmd.SilenceErrors = true, true
	require.ErrorContains(t, cmd.ExecuteContext(t.Context()), "unknown flag")

	for _, args := range [][]string{
		{"status", "0"}, {"evaluate", "invalid"}, {"remove", "0"}, {"reconfirm", "invalid"},
		{"list", "--category", ""},
		{"list", "--identifier-type", "", "--identifier", "", "--category", "newsletters"},
		{"list", "--identifier-type", "email", "--identifier", " "},
	} {
		cmd := newTriageFeedbackCommand()
		cmd.SetArgs(args)
		cmd.SilenceUsage, cmd.SilenceErrors = true, true
		err := cmd.ExecuteContext(t.Context())
		require.Error(t, err)
		assert.Equal(t, 2, ExitCode(err))
	}
}
