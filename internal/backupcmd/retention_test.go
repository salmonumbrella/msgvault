package backupcmd

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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
	for i, tag := range []string{"first\nextra", "", "latest"} {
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
	assert.Equal(t, ids[:2], lines[1:])
	after, err := repo.ListSnapshots()
	require.NoError(t, err)
	assert.Len(t, after, len(ids))
}

func TestApplyBackupRetentionForceUnlockShared(t *testing.T) {
	repo, ids := retentionRepo(t)
	// A crashed reader left a fresh lock without a heartbeat.
	require.NoError(t, os.WriteFile(repo.Path("locks", "shared-orphan.json"), []byte("{}"), 0600))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	result, err := applyBackupRetention(ctx, repo, backupapp.New("test"), 1, false, true)
	require.NoError(t, err)
	assert.ElementsMatch(t, ids[:2], result.Forgotten)
}

func TestRunPruneDryRunWithReader(t *testing.T) {
	repo, _ := retentionRepo(t)
	lock, err := repo.AcquireSharedLock("verify", false)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.Release()) })
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, force := range []bool{true, false} {
		require.NoError(t, RunPrune(ctx, io.Discard, repo, "test", 1, true, force))
		locks, err := filepath.Glob(repo.Path("locks", "shared-*.json"))
		require.NoError(t, err)
		assert.Len(t, locks, 1)
	}
}

func damageRetentionPack(t *testing.T, repo *backup.Repo, index int) {
	t.Helper()
	snapshots, err := repo.ListSnapshots()
	require.NoError(t, err)
	require.Len(t, snapshots[index].NewPacks, 1)
	id := snapshots[index].NewPacks[0]
	path := repo.Path("packs", id[:2], id+backupapp.New("test").PackFileExtension())
	require.NoError(t, os.Rename(path, path+".saved"))
}

func TestApplyBackupRetentionDamagedPack(t *testing.T) {
	t.Run("forgotten only", func(t *testing.T) {
		repo, ids := retentionRepo(t)
		damageRetentionPack(t, repo, 1)
		result, err := applyBackupRetention(t.Context(), repo, backupapp.New("test"), 1, false, false)
		require.NoError(t, err)
		assert.ElementsMatch(t, ids[:2], result.Forgotten)
	})
	t.Run("shared with kept", func(t *testing.T) {
		repo, ids := retentionRepo(t)
		damageRetentionPack(t, repo, 0)
		for _, dry := range []bool{true, false} {
			_, err := applyBackupRetention(t.Context(), repo, backupapp.New("test"), 1, dry, false)
			require.ErrorContains(t, err, "kept snapshot "+ids[2])
			after, err := repo.ListSnapshots()
			require.NoError(t, err)
			assert.Len(t, after, len(ids))
		}
	})
}

func TestRunPruneWriteError(t *testing.T) {
	repo, _ := retentionRepo(t)
	reader, writer := io.Pipe()
	require.NoError(t, reader.Close())
	require.ErrorIs(t, RunPrune(t.Context(), writer, repo, "test", 1, true, false), io.ErrClosedPipe)
	require.ErrorIs(t, RunPrune(t.Context(), writer, repo, "test", 1, false, false), io.ErrClosedPipe)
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
	assert.ElementsMatch(t, dry.Forgotten, partial.Forgotten)
	// On retry there is nothing left to forget, but the lock still needs overriding.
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
