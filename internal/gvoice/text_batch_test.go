package gvoice

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func textTakeout(tb testing.TB, count int) string {
	tb.Helper()
	dir := writeVoice(tb)
	var html strings.Builder
	html.WriteString(`<html><body><div class="hChatLog hfeed">`)
	for i := range count {
		fmt.Fprintf(&html, `<div class="message"><abbr class="dt" title="2024-01-02T03:%02d:%02d.000Z">Jan 2</abbr>
<cite class="sender vcard"><a class="tel" href="tel:+12025550101"><span class="fn">Peer</span></a></cite>
<q>text%d</q></div>`, i/60, i%60, i)
	}
	html.WriteString("</div></body></html>")
	path := filepath.Join(dir, "Calls", "Peer - Text - 2024-01-02T03_00_00Z.html")
	require.NoError(tb, os.WriteFile(path, []byte(html.String()), 0o600))
	return dir
}

type cancelOnVoiceWarning struct {
	slog.Handler

	cancel context.CancelFunc
}

func (h cancelOnVoiceWarning) Enabled(_ context.Context, level slog.Level) bool {
	return level >= slog.LevelWarn
}

func (h cancelOnVoiceWarning) Handle(context.Context, slog.Record) error {
	h.cancel()
	return nil
}

func TestTextBatchCancelOnLastSkippedEntry(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_conversation BEFORE INSERT ON conversations
		BEGIN SELECT RAISE(ABORT, 'reject conversation'); END`)
	require.NoError(t, err)

	// Interrupt as the importer reports the only entry's preparation failure.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logger := slog.New(cancelOnVoiceWarning{slog.DiscardHandler, cancel})
	client := newVoiceClient(t, textTakeout(t, 1), "", WithLogger(logger))
	source, err := st.GetOrCreateSourceContext(ctx, "google_voice", client.Identifier())
	require.NoError(t, err)
	summary, err := client.Import(ctx, st, source.ID)
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	require.NotNil(t, summary)
	assert.Equal(t, 1, summary.Skipped)
	assert.Zero(t, summary.MessagesImported)
	require.ErrorIs(t, err, context.Canceled)
}

func TestTextBatchFailure(t *testing.T) {
	for _, action := range []string{"ABORT", "ROLLBACK"} {
		t.Run(action, func(t *testing.T) {
			st := testutil.NewSQLiteTestStore(t)
			// Fail after the message, body, raw HTML and recipients have been written.
			_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_text BEFORE INSERT ON message_labels
				WHEN (SELECT snippet FROM messages WHERE id = NEW.message_id) = 'text1'
				BEGIN SELECT RAISE(`+action+`, 'reject text'); END`)
			require.NoError(t, err)
			client := newVoiceClient(t, textTakeout(t, 5), "", WithLimit(3))
			summary, err := clientImport(t, client, st)
			require.NotNil(t, summary)
			var got string
			require.NoError(t, st.DB().QueryRowContext(t.Context(),
				`SELECT COALESCE(group_concat(snippet), '') FROM (SELECT snippet FROM messages ORDER BY snippet)`).Scan(&got))
			if action == "ROLLBACK" {
				require.Error(t, err)
				assert.Zero(t, summary.MessagesImported)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, 3, summary.MessagesImported)
			assert.Equal(t, 1, summary.Skipped)
			assert.Equal(t, "text0,text2,text3", got)
		})
	}
}

func TestTextBatchLateRollback(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_second_batch BEFORE INSERT ON messages
		WHEN NEW.snippet = 'text51'
		BEGIN SELECT RAISE(ROLLBACK, 'reject second batch'); END`)
	require.NoError(t, err)

	summary, err := clientImport(t, newVoiceClient(t, textTakeout(t, 52), ""), st)
	require.ErrorContains(t, err, "reject second batch")
	require.NotNil(t, summary)
	assert.Equal(t, 50, summary.MessagesImported)
	var count int
	var preview string
	require.NoError(t, st.DB().QueryRowContext(t.Context(),
		"SELECT message_count, last_message_preview FROM conversations").Scan(&count, &preview))
	assert.Equal(t, 50, count)
	assert.Equal(t, "text49", preview)
}

func TestTextBatchMissingOriginal(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	client := newVoiceClient(t, textTakeout(t, 2), "")
	require.NoError(t, client.buildIndex())
	require.Len(t, client.index, 2)
	path := client.index[0].FilePath
	require.NoError(t, os.Remove(path))

	summary, err := clientImport(t, client, st)
	require.NoError(t, err)
	assert.Zero(t, summary.MessagesImported)
	assert.Equal(t, 2, summary.Skipped)
}

func TestTextBatchIndexFailureContinues(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	if !st.FTS5Available() {
		t.Skip("FTS5 not available")
	}
	_, err := st.DB().ExecContext(t.Context(), "DROP TABLE messages_fts")
	require.NoError(t, err)
	summary := importVoice(t, st, textTakeout(t, 2), "")
	assert.Equal(t, 2, summary.MessagesImported)
	assert.Zero(t, summary.Skipped)
	var count int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM message_labels").Scan(&count))
	assert.Equal(t, 2, count)
}

// BenchmarkTextImportWAL measures a first import on a fresh archive per iteration.
func BenchmarkTextImportWAL(b *testing.B) {
	const count = 100
	dir := textTakeout(b, count)
	var total int64
	b.ResetTimer()
	for range b.N {
		b.StopTimer()
		client, err := NewClient(dir)
		require.NoError(b, err)
		path := filepath.Join(b.TempDir(), "voice.db")
		st, err := store.Open(path)
		require.NoError(b, err)

		require.NoError(b, st.InitSchema())
		source, err := st.GetOrCreateSourceContext(b.Context(), "google_voice", client.Identifier())
		require.NoError(b, err)
		// Keep the connection-local autocheckpoint setting for the whole import.
		db := st.DB()
		db.SetMaxOpenConns(1)
		_, err = db.ExecContext(b.Context(), "PRAGMA wal_autocheckpoint=0")
		require.NoError(b, err)
		var busy, frames, copied int
		require.NoError(b, db.QueryRowContext(b.Context(), "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &copied))
		require.Zero(b, busy)
		b.StartTimer()
		summary, err := client.Import(b.Context(), st, source.ID)
		b.StopTimer()
		require.NoError(b, err)
		require.Equal(b, count, summary.MessagesImported)
		require.Zero(b, summary.Skipped)
		info, err := os.Stat(path + "-wal")
		require.NoError(b, err)
		total += info.Size()
		require.NoError(b, st.Close())
		b.StartTimer()
	}
	b.ReportMetric(float64(total)/float64(b.N*count), "WAL-B/msg")
}
