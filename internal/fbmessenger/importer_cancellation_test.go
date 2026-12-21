package fbmessenger

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/search"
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

	resumed, err := ImportDYI(t.Context(), st, ImportOptions{
		Me: "test.user@facebook.messenger", RootDir: root, Limit: 2,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 3, resumed.MessagesProcessed)
	assert.EqualValues(t, 3, resumed.MessagesAdded)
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

type cancelOnSkippedText struct {
	slog.Handler

	cancel context.CancelFunc
}

func (cancelOnSkippedText) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (h cancelOnSkippedText) Handle(_ context.Context, record slog.Record) error {
	if record.Message == "fbmessenger: skip text message" {
		h.cancel()
	}
	return nil
}

// Cancel either while the second thread is writing or after a later thread
// commits. Neither path may checkpoint past the rejected reaction.
// Not parallel: CancelAfterCommit replaces the process-wide SQL logger.
func TestImportDYI_RetryRejectedText(t *testing.T) {
	for _, phase := range []string{"mid-batch", "later-thread"} {
		t.Run(phase, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root := writeThreadFixtures(t, 3, func(i int, dir string) string {
				if i != 1 {
					return ""
				}
				png, err := os.ReadFile("testdata/json_with_media/your_activity_across_facebook/messages/inbox/bob_XYZ789/photos/tiny.png")
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "tiny.png"), png, 0600))
				return `{
				"participants":[{"name":"Test User"},{"name":"Friend"}],"title":"Friend",
				"messages":[
					{"sender_name":"Friend","timestamp_ms":1600000000000,"content":"first"},
					{"sender_name":"Friend","timestamp_ms":1600000001000,"content":"retryme",
					 "reactions":[{"actor":"Test User","reaction":"reject"}]},
					{"sender_name":"Friend","timestamp_ms":1600000002000,"content":"third"},
					{"sender_name":"Friend","timestamp_ms":1600000003000,"content":"photo",
					 "photos":[{"uri":"messages/inbox/thread_01_OK/tiny.png"}]},
					{"sender_name":"Friend","timestamp_ms":1600000004000,"content":"last"}
				]}`
			})

			reject := `CREATE TRIGGER reject_reaction BEFORE INSERT ON reactions
				BEGIN SELECT RAISE(ABORT, 'synthetic reaction failure'); END`
			restore := "DROP TRIGGER reject_reaction"
			if st.IsPostgreSQL() {
				reject = "ALTER TABLE reactions ADD CONSTRAINT reject_reaction CHECK (reaction_value <> 'reject')"
				restore = "ALTER TABLE reactions DROP CONSTRAINT reject_reaction"
			}
			_, err := st.DB().ExecContext(t.Context(), reject)
			require.NoError(t, err)

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			opts := ImportOptions{Me: "test.user@facebook.messenger", RootDir: root, AttachmentsDir: t.TempDir()}
			if phase == "mid-batch" {
				// The warning fires inside the transaction, after the first
				// message succeeded and the second savepoint rolled back.
				opts.Logger = slog.New(cancelOnSkippedText{Handler: slog.DiscardHandler, cancel: cancel})
			} else {
				testutil.CancelAfterCommit(t, cancel, func() bool {
					return countMessages(t, st, "snippet = 'hello from 2'") > 0
				})
			}
			summary, err := ImportDYI(ctx, st, opts)
			require.ErrorIs(t, err, context.Canceled)
			if phase == "mid-batch" {
				assert.EqualValues(t, 1, summary.MessagesAdded)
				assert.Equal(t, 1, countMessages(t, st, ""))
			} else {
				assert.True(t, summary.HardErrors)
				assert.EqualValues(t, 6, summary.MessagesAdded)
				assert.Equal(t, 1, summary.AttachmentsStored)
				assert.Equal(t, 4, countMessages(t, st, "snippet IN ('first','third','photo','last')"))
			}
			assert.Zero(t, countMessages(t, st, "snippet LIKE 'retryme%'"))

			_, err = st.DB().ExecContext(t.Context(), restore)
			require.NoError(t, err)
			resumed := importFixture(t, st, root)
			assert.True(t, resumed.WasResumed)
			assert.False(t, resumed.HardErrors)
			assert.EqualValues(t, 7, resumed.MessagesProcessed)
			assert.EqualValues(t, 7, resumed.MessagesAdded)
			assert.Equal(t, 2, resumed.ThreadsProcessed)
			assert.Equal(t, 1, resumed.ReactionsAdded)
			assert.Equal(t, 7, countMessages(t, st, ""))
			_, total, err := st.SearchMessagesQueryContext(t.Context(), &search.Query{TextTerms: []string{"retryme"}}, 0, 10)
			require.NoError(t, err)
			assert.EqualValues(t, 1, total)
		})
	}
}
