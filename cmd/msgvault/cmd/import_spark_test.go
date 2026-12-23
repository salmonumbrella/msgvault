package cmd

import (
	"bytes"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportSparkRejectsRemote(t *testing.T) {
	server, requests := newDaemonCLIRunnerTestServer(t, nil, `{"type":"complete"}`)
	ctx := configureRemoteDaemonForTest(t, server.URL)
	t.Setenv(daemonCLISubprocessEnv, "")
	command := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	command.SetContext(ctx)
	group := &cobra.Command{Use: "import"}
	group.AddCommand(newImportSparkCmd())
	command.AddCommand(group)
	command.SetArgs([]string{"import", "spark", "me@example.test"})
	require.ErrorContains(t, command.Execute(), "run it on the daemon host with --local")
	assert.Zero(t, requests.Load())
}

func TestSparkDraftParent(t *testing.T) {
	f := newDraftReplyFixture(t)
	st := f.store
	src, err := st.GetOrCreateSource("spark", "me@example.test")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(t.Context(), src.ID, "1", "Question")
	require.NoError(t, err)
	id, err := st.PersistMessageContext(t.Context(), &store.MessagePersistData{
		Message: &store.Message{SourceID: src.ID, SourceMessageID: "1", ConversationID: conv, MessageType: "email"},
		RawMIME: []byte(`{"body":"question"}`), RawFormat: "spark_json",
	})
	require.NoError(t, err)
	adapter := f.grantedAdapter()
	for _, reply := range []bool{true, false} {
		_, _, _, err := adapter.resolveDraftTarget(t.Context(), &id, "", f.source.ID, true, testutil.IMAPTestUsername, nil, reply)
		var coded *api.CLIRunCodedError
		require.ErrorAs(t, err, &coded)
		assert.Equal(t, "invalid_parent", coded.Code)
		assert.ErrorContains(t, coded.Err, "Spark messages lack original MIME")
	}

	raw := []byte("From: sender@example.test\r\nTo: " + testutil.IMAPTestUsername + "\r\nSubject: Imported\r\n\r\nbody")
	require.NoError(t, st.UpsertMessageRaw(id, raw))
	for _, reply := range []bool{true, false} {
		target, _, _, err := adapter.resolveDraftTarget(t.Context(), &id, "", f.source.ID, true, testutil.IMAPTestUsername, nil, reply)
		require.NoError(t, err)
		assert.Equal(t, raw, target.raw)
	}
}

func TestImportSparkReportsPartialFailure(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	testutil.FakeSpark(t)
	t.Setenv("FIRST", `{"emails":[{"id":1,"date":"2025-01-01T00:00:00Z"},{"id":2,"date":"2025-01-02T00:00:00Z"}],"page":{"has_more":false}}`)
	t.Setenv("THREAD", `{"messages":[{"id":1,"type":"email","date":"2025-01-01T00:00:00Z"}]}`)
	command := &cobra.Command{Use: "test", SilenceUsage: true, SilenceErrors: true}
	command.SetContext(testInvocationContext(t.Context(), cfg, invocationOptions{}))
	group := &cobra.Command{Use: "import"}
	group.AddCommand(newImportSparkCmd())
	command.AddCommand(group)
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetArgs([]string{"import", "spark", "me@example.test"})
	require.ErrorContains(t, command.Execute(), "missing from thread")
	assert.Contains(t, output.String(), "Messages saved: 1\nMessages failed: 1")
}
