package cmd

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/cachebuild"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportDiscordCallsEndToEnd(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	home := t.TempDir()
	native := testutil.WriteFile(t, t.TempDir(), "native.json", []byte(`{"id":"333","channel_id":"222","type":3,"author":{"id":"111","username":"Alex"},"timestamp":"2026-01-01T00:00:00Z","call":{"participants":["111"]}}`))
	out, err := runRootForTest(t, home, "import", "discord-calls", "--me", "111", native)
	require.NoError(t, err)
	assert.Contains(t, out, "1 added")
	// A kept native call can still change the conversation in the cache.
	export := testutil.WriteFile(t, t.TempDir(), "calls.json", []byte(`{"channel":{"id":"222","type":"DirectTextChat"},"messages":[{"id":"333","type":"Call","author":{"id":"111","name":"Alex"},"timestamp":"2026-01-01T00:00:00Z"}]}`))
	_, err = runRootForTest(t, home, "import", "discord-calls", "--me", "111", export)
	require.NoError(t, err)
	dbPath := filepath.Join(home, "msgvault.db")
	assert.False(t, cachebuild.NeedsBuildContext(t.Context(), dbPath, filepath.Join(home, "analytics")).NeedsBuild)
	st, err := store.OpenForTest(t.Context(), dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	startStoreQueryAPIDaemon(t, home, st)
	done := captureStdout(t)
	_, err = runRootForTest(t, home, "search", "call", "--message-type", "discord_call", "--json")
	out = done()
	require.NoError(t, err)
	assert.Contains(t, out, "Alex started a call")
}
