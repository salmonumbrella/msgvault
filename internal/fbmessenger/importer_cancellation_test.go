package fbmessenger

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

// Cancel after the second thread commits but before its checkpoint.
// The resumed import must replay it without duplicating the batch.
//
// Not parallel: it replaces the process-wide slog default and SQL log options.
func TestImportDYI_CancelledWriteDoesNotCheckpointPastThread(t *testing.T) {
	st := testutil.NewTestStore(t)
	root := writeMultiThreadFixture(t, 3)
	queryCtx := context.WithoutCancel(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var n int
		require.NoError(t, st.DB().QueryRowContext(queryCtx, st.Rebind(
			`SELECT COUNT(*) FROM messages WHERE snippet = ?`), "hello from 1").Scan(&n))
		return n > 0
	})
	summary, err := ImportDYI(ctx, st, ImportOptions{Me: "test.user@facebook.messenger", RootDir: root, Format: formatAuto, AttachmentsDir: t.TempDir()})
	require.ErrorIs(t, err, context.Canceled)
	require.True(t, canceled())
	assert.EqualValues(t, 2, summary.MessagesAdded)
	var body string
	require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind(
		`SELECT body_text FROM message_bodies WHERE message_id = (SELECT id FROM messages WHERE snippet = ?)`), "hello from 1").Scan(&body))
	assert.Equal(t, "hello from 1", body)

	resumed := importFixture(t, st, root)
	assert.True(t, resumed.WasResumed)
	assert.Equal(t, 2, resumed.ThreadsProcessed)
	assert.Equal(t, 3, countMessages(t, st, ""))
}

// A cancel after the last thread's message commits fails that thread's
// checkpoint and ends the thread loop. The import must report the
// cancellation so its sync run is not recorded as completed, and the
// committed threads still need current conversation statistics.
//
// Not parallel: it replaces the process-wide slog default and SQL log options.
func TestImportDYI_CancelInLastThreadFailsSyncAndRefreshesStats(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	st := testutil.NewTestStore(t)
	root := writeMultiThreadFixture(t, 3)

	queryCtx := context.WithoutCancel(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var n int
		require.NoError(st.DB().QueryRowContext(queryCtx, st.Rebind(
			`SELECT COUNT(*) FROM messages WHERE snippet = ?`), "hello from 2").Scan(&n))
		return n > 0
	})

	_, err := ImportDYI(ctx, st, ImportOptions{
		Me:             "test.user@facebook.messenger",
		RootDir:        root,
		Format:         formatAuto,
		AttachmentsDir: t.TempDir(),
	})
	require.ErrorIs(err, context.Canceled)
	require.True(canceled(), "the cancel must land after the last thread's message commits")

	var status string
	require.NoError(st.DB().QueryRowContext(t.Context(),
		`SELECT status FROM sync_runs ORDER BY id DESC LIMIT 1`).Scan(&status))
	assert.NotEqual("completed", status, "an interrupted import must not be recorded as completed")
	var counted, stored int
	require.NoError(st.DB().QueryRowContext(t.Context(),
		`SELECT COALESCE(SUM(message_count), 0) FROM conversations`).Scan(&counted))
	require.NoError(st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages`).Scan(&stored))
	assert.Equal(3, stored)
	assert.Equal(stored, counted, "conversation message counts must cover every committed message")
}
