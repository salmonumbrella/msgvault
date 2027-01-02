//go:build sqlite_vec

package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/vector/hybrid"
)

func TestRemoveAccountForgetsReusedMessageID(t *testing.T) {
	f := newLocalActivationFixture(t, "nomic-embed-text")
	f.start(t)
	query := hybrid.SearchRequest{Mode: hybrid.ModeVector, FreeText: "orchard", Limit: 10}
	search := f.handle.vf.HybridEngine.Search
	before, _, err := search(f.ctx, query)
	require.NoError(t, err)
	require.Len(t, before, 1)
	f.cfg.Vector.Enabled = false
	require.NoError(t, executeRemoveAccount(f.ctx, t, "archive@example.test"))
	// A direct store write, like a scheduled Gmail or IMAP sync, runs no cleanup first.
	_, id, err := testutil.CreateIndexedSourceMessage(f.ctx, f.store, "new@example.test", "later", "Train", "Train timetable")
	require.NoError(t, err)
	require.Equal(t, before[0].MessageID, id)
	after, _, err := search(f.ctx, query)
	require.NoError(t, err)
	assert.Empty(t, after)
}

func TestLocalEmbeddingsActivationResolvesRelativeBuilderStorage(t *testing.T) {
	require := require.New(t)
	f := newLocalActivationFixture(t, "")
	content, err := os.ReadFile(f.cfg.ConfigFilePath())
	require.NoError(err)
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(os.WriteFile(path, content, 0o600))
	snapshot, err := config.ReadConfigFile(path)
	require.NoError(err)
	snapshot, err = config.EditConfigTables(path, snapshot.ETag, []config.TableEdit{{Path: []string{"vector"}, Values: map[string]any{"db_path": "relative-vectors.db"}}})
	require.NoError(err)
	loaded, err := config.LoadConfigFile(snapshot, f.cfg.HomeDir)
	require.NoError(err)
	*f.cfg = *loaded
	f.start(t)
	require.NoError(f.controller.Enable(f.ctx, func(api.LocalEmbeddingsStatus) {}))
	results, _, err := f.handle.vf.HybridEngine.Search(f.ctx, hybrid.SearchRequest{Mode: hybrid.ModeVector, FreeText: "orchard", Limit: 10})
	require.NoError(err)
	require.Len(results, 1)
}

func TestLocalEmbeddingsRefusesPendingArchiveStorageChange(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	f := newLocalActivationFixture(t, "")
	f.start(t)
	value := filepath.Join(t.TempDir(), "other-archive.db")
	snapshot, err := config.ReadConfigFile(f.cfg.ConfigFilePath())
	require.NoError(err)
	written, err := config.EditConfigTables(f.cfg.ConfigFilePath(), snapshot.ETag, []config.TableEdit{{Path: []string{"data"}, Values: map[string]any{"database_url": value}}})
	require.NoError(err)
	installs, builds := f.installs, len(f.runner.calls)
	err = f.controller.Enable(f.ctx, func(api.LocalEmbeddingsStatus) {})
	require.ErrorContains(err, "Restart msgvault")
	assert.Equal(installs, f.installs, "a pending storage change must be refused before installation")
	assert.Len(f.runner.calls, builds, "the builder must keep the serving archive")
	after, err := config.ReadConfigFile(f.cfg.ConfigFilePath())
	require.NoError(err)
	assert.Equal(written.Content, after.Content, "the refused activation must leave the pending settings unchanged")
}
