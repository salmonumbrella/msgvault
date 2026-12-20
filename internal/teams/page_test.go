package teams

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func importChatPage(t *testing.T, st *store.Store) (*ImportSummary, error) {
	t.Helper()
	var messages []string
	for i := range 50 {
		messages = append(messages, fmt.Sprintf(`{"id":"m%d","createdDateTime":"2025-01-01T00:00:00Z","lastModifiedDateTime":"2025-01-01T00:00:00Z","body":{"contentType":"text","content":"Synthetic message %d"}}`, i, i))
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if selfChatAbsent(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/me/chats":
			_, _ = fmt.Fprint(w, `{"value":[{"id":"page","chatType":"group"}]}`)
		case strings.HasSuffix(r.URL.Path, "/members"):
			_, _ = fmt.Fprint(w, `{"value":[]}`)
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = fmt.Fprintf(w, `{"value":[%s]}`, strings.Join(messages, ","))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	imp := NewImporter(st, NewClient(srv.URL, func(context.Context) (string, error) { return "synthetic", nil }, 1000))
	return imp.Import(t.Context(), ImportOptions{Email: "owner@example.test"})
}

func TestTeamsPageRollsBackOnlyFailedMessage(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_middle BEFORE INSERT ON message_raw
WHEN (SELECT source_message_id FROM messages WHERE id=NEW.message_id)='chat:page:m25'
BEGIN SELECT RAISE(ABORT,'middle message blocked'); END`)
	require.NoError(t, err)
	sum, err := importChatPage(t, st)
	require.ErrorContains(t, err, "middle message blocked")
	require.EqualValues(t, 49, sum.MessagesAdded)
	require.EqualValues(t, 49, sum.MessagesProcessed)
	var total, failed, archived int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*), SUM(source_message_id='chat:page:m25'), COUNT(r.message_id)
FROM messages m LEFT JOIN message_raw r ON r.message_id=m.id`).Scan(&total, &failed, &archived))
	require.Equal(t, 49, total)
	require.Zero(t, failed)
	require.Equal(t, total, archived)
	_, err = st.GetLastSuccessfulSync(sum.SourceID)
	require.ErrorIs(t, err, store.ErrSyncRunNotFound)
}

func TestTeamsPageWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "teams.db")
	st := testutil.NewSQLiteTestStoreAt(t, path)
	st.DB().SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA wal_autocheckpoint=0", "PRAGMA wal_checkpoint(TRUNCATE)"} {
		_, err := st.DB().ExecContext(t.Context(), q)
		require.NoError(t, err)
	}
	sum, err := importChatPage(t, st)
	require.NoError(t, err)
	require.EqualValues(t, 50, sum.MessagesAdded)
	info, err := os.Stat(path + "-wal")
	require.NoError(t, err)
	require.Positive(t, info.Size())
	t.Logf("%d WAL bytes for %d messages (%.1f bytes/message)", info.Size(), sum.MessagesAdded, float64(info.Size())/float64(sum.MessagesAdded))
}

// RAISE(ROLLBACK) destroys the savepoint too. The transaction error must
// discard both the first half of the page and its tentative counters.
func TestTeamsPageLosesTransaction(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER lose_page BEFORE INSERT ON messages
WHEN NEW.source_message_id='chat:page:m25'
BEGIN SELECT RAISE(ROLLBACK,'page transaction lost'); END`)
	require.NoError(t, err)
	sum, err := importChatPage(t, st)
	require.ErrorContains(t, err, "page transaction lost")
	require.Zero(t, sum.MessagesAdded)
	require.Zero(t, sum.MessagesProcessed)
	var total int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM messages").Scan(&total))
	require.Zero(t, total)
	run, err := st.GetLatestSync(sum.SourceID)
	require.NoError(t, err)
	require.Equal(t, store.SyncStatusFailed, run.Status)
	state, err := LoadSyncState(run.CursorBefore.String)
	require.NoError(t, err)
	require.Empty(t, state.ChatCursor("page"))
}
