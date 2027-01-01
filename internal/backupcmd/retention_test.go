package backupcmd

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestApplyBackupRetentionKeepsRestorableSnapshots(t *testing.T) {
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
	for i := range 3 {
		_, err = st.UpsertMessage(&store.Message{ConversationID: thread, SourceID: source.ID, SourceMessageID: strconv.Itoa(i), MessageType: "email"})
		require.NoError(t, err)
		m, err := backup.Create(ctx, repo, app, opts)
		require.NoError(t, err)
		ids = append(ids, m.SnapshotID)
	}
	dry, err := applyBackupRetention(ctx, repo, app, 1, true, false)
	require.NoError(t, err)
	require.NotEmpty(t, dry.Forgotten)
	after, err := repo.ListSnapshots()
	require.NoError(t, err)
	assert.Len(t, after, len(ids))

	// Interrupt cleanup after Forget, then retry with no more snapshots to forget.
	packs := repo.Path("packs")
	require.NoError(t, os.Rename(packs, packs+".saved"))
	partial, err := applyBackupRetention(ctx, repo, app, 1, false, false)
	require.Error(t, err)
	assert.Equal(t, dry.Forgotten, partial.Forgotten)
	require.NoError(t, os.Rename(packs+".saved", packs))
	retry, err := applyBackupRetention(ctx, repo, app, 1, false, false)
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
