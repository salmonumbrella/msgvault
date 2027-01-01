package backupcmd

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func retentionRepo(t *testing.T) (*backup.Repo, []string) {
	t.Helper()
	ctx := t.Context()
	dir := t.TempDir()
	opts := backup.CreateOptions{DBPath: filepath.Join(dir, "msgvault.db"), ContentDir: filepath.Join(dir, "attachments"), DataDir: dir}
	require.NoError(t, os.Mkdir(opts.ContentDir, 0700))
	st := testutil.NewSQLiteTestStoreAt(t, opts.DBPath)
	source, err := st.GetOrCreateSource("gmail", "backup@example.com")
	require.NoError(t, err)
	thread, err := st.EnsureConversation(ctx, source.ID, "thread", "Retention")
	require.NoError(t, err)
	repo, err := backup.Init(filepath.Join(t.TempDir(), "repo"))
	require.NoError(t, err)
	app := backupapp.New("test")
	var ids []string
	for i, tag := range []string{"first", "", "latest"} {
		opts.Tag = tag
		_, err = st.UpsertMessage(&store.Message{ConversationID: thread, SourceID: source.ID, SourceMessageID: strconv.Itoa(i), MessageType: "email"})
		require.NoError(t, err)
		m, err := backup.Create(ctx, repo, app, opts)
		require.NoError(t, err)
		ids = append(ids, m.SnapshotID)
	}
	return repo, ids
}

func TestRunPruneDryRun(t *testing.T) {
	repo, ids := retentionRepo(t)
	lock, err := repo.AcquireExclusiveLock("create", false)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Release()) })
	var out bytes.Buffer
	require.NoError(t, RunPrune(t.Context(), &out, repo, "test", 1, true, true))
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	assert.Equal(t, "Would forget 2 snapshots", lines[0])
	assert.ElementsMatch(t, []string{ids[0] + " first", ids[1]}, lines[1:])
	after, err := repo.ListSnapshots()
	require.NoError(t, err)
	assert.Len(t, after, len(ids))
}

func TestApplyBackupRetentionDamagedKeptSnapshot(t *testing.T) {
	repo, ids := retentionRepo(t)
	packs := repo.Path("packs")
	require.NoError(t, os.Rename(packs, packs+".saved"))
	for _, dry := range []bool{true, false} {
		_, err := applyBackupRetention(t.Context(), repo, backupapp.New("test"), 1, dry, false)
		assert.Error(t, err)
		after, err := repo.ListSnapshots()
		require.NoError(t, err)
		assert.Len(t, after, len(ids))
	}
}

type failedPruneWriter struct{}

func (failedPruneWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestRunPruneWriteError(t *testing.T) {
	repo, _ := retentionRepo(t)
	for _, dry := range []bool{true, false} {
		err := RunPrune(t.Context(), failedPruneWriter{}, repo, "test", 1, dry, false)
		assert.ErrorIs(t, err, io.ErrClosedPipe)
	}
}

// Prune asks for the pack extension before acquiring its exclusive lock.
// Simulate another writer starting in the gap after Forget releases its lock.
type lockAfterForgetApp struct {
	backup.App
	beforePrune func()
}

func (a lockAfterForgetApp) PackFileExtension() string {
	a.beforePrune()
	return a.App.PackFileExtension()
}

func TestApplyBackupRetentionKeepsRestorableSnapshots(t *testing.T) {
	ctx := t.Context()
	repo, ids := retentionRepo(t)
	app := backupapp.New("test")
	dry, err := applyBackupRetention(ctx, repo, app, 1, true, false)
	require.NoError(t, err)
	require.NotEmpty(t, dry.Forgotten)
	var competing *backup.RepoLock
	interrupt := lockAfterForgetApp{app, func() {
		after, err := repo.ListSnapshots()
		require.NoError(t, err)
		if competing == nil && len(after) == len(ids)-len(dry.Forgotten) {
			competing, err = repo.AcquireExclusiveLock("create", false)
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, competing.Release()) })
		}
	}}
	partial, err := applyBackupRetention(ctx, repo, interrupt, 1, false, true)
	require.ErrorIs(t, err, backup.ErrRepoLocked)
	assert.Equal(t, dry.Forgotten, partial.Forgotten)
	// On retry there is nothing left to forget, so Prune gets the override.
	retry, err := applyBackupRetention(ctx, repo, app, 1, false, true)
	require.NoError(t, err)
	assert.Empty(t, retry.Forgotten)
	assert.Positive(t, retry.PacksRemoved)
	assert.Positive(t, retry.BytesRemoved)
	verified, err := backup.Verify(ctx, repo, app, backup.VerifyOptions{All: true})
	require.NoError(t, err)
	assert.Empty(t, verified.Problems)
	assert.Len(t, verified.Snapshots, len(ids)-len(partial.Forgotten))
	assert.Contains(t, verified.Snapshots, ids[len(ids)-1])
}
