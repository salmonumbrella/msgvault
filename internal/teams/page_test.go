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

func importChatPage(t *testing.T, st *store.Store, queue EmbedEnqueuer) (*ImportSummary, error) {
	t.Helper()
	var messages []string
	for i := range 50 {
		messages = append(messages, fmt.Sprintf(`{"id":"m%d","createdDateTime":"2025-01-01T00:00:00Z","lastModifiedDateTime":"2025-01-01T00:00:00Z","body":{"contentType":"text","content":"Synthetic message %d"}}`, i, i))
	}
	if queue != nil {
		messages[0] = strings.Replace(messages[0], `"id":"m0"`, `"id":"m0","replyToId":"m49"`, 1)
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
	return imp.Import(t.Context(), ImportOptions{Email: "owner@example.test", EmbedEnqueuer: queue})
}

func TestTeamsPageRollsBackOnlyFailedMessage(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_middle BEFORE INSERT ON message_raw
WHEN (SELECT source_message_id FROM messages WHERE id=NEW.message_id)='chat:page:m25'
BEGIN SELECT RAISE(ABORT,'middle message blocked'); END`)
	require.NoError(t, err)
	queue := &recordingEnqueuer{}
	sum, err := importChatPage(t, st, queue)
	require.ErrorContains(t, err, "middle message blocked")
	require.EqualValues(t, 49, sum.MessagesAdded)
	require.EqualValues(t, 49, sum.MessagesProcessed)
	var total, failed, archived int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*), SUM(source_message_id='chat:page:m25'), COUNT(r.message_id)
FROM messages m LEFT JOIN message_raw r ON r.message_id=m.id`).Scan(&total, &failed, &archived))
	require.Equal(t, 49, total)
	require.Zero(t, failed)
	require.Equal(t, total, archived)
	var linked int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages child JOIN messages parent ON child.reply_to_message_id=parent.id WHERE child.source_message_id='chat:page:m0' AND parent.source_message_id='chat:page:m49'`).Scan(&linked))
	require.Equal(t, 1, linked)
	require.Len(t, queue.ids, total)
	rows, err := st.DB().QueryContext(t.Context(), "SELECT id FROM messages")
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var stored []int64
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		stored = append(stored, id)
	}
	require.NoError(t, rows.Err())
	require.ElementsMatch(t, stored, queue.ids)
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
	sum, err := importChatPage(t, st, nil)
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
	sum, err := importChatPage(t, st, nil)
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

func TestTeamsPageIndexFailureKeepsArchive(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	require.True(t, st.FTS5Available())
	st.DB().SetMaxOpenConns(1)
	// Shadow the virtual table on this connection so a single FTS write
	// fails without changing the archive or rebuilding the search index.
	_, err := st.DB().ExecContext(t.Context(), `CREATE TEMP TABLE messages_fts(message_id,subject,body,from_addr,to_addr,cc_addr);
CREATE TEMP TRIGGER reject_index BEFORE INSERT ON messages_fts
WHEN NEW.body='Synthetic message 25' BEGIN SELECT RAISE(ABORT,'index blocked'); END`)
	require.NoError(t, err)
	sum, err := importChatPage(t, st, nil)
	require.NoError(t, err)
	require.EqualValues(t, 1, sum.Errors)
	require.EqualValues(t, 50, sum.MessagesAdded)
	var indexed, archived int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(f.message_id),COUNT(r.message_id) FROM message_raw r LEFT JOIN messages_fts f ON f.message_id=r.message_id`).Scan(&indexed, &archived))
	require.Equal(t, 49, indexed)
	require.Equal(t, 50, archived)
}

func TestTeamsPageMeetingFailureFinishesCommittedPeers(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_first_note BEFORE INSERT ON messages
		WHEN NEW.source_message_id='call:meeting:first'
		BEGIN SELECT RAISE(ABORT,'meeting note blocked'); END`)
	require.NoError(t, err)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if selfChatAbsent(w, r) {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/me/chats":
			_, _ = fmt.Fprint(w, `{"value":[{"id":"meeting","chatType":"meeting"}]}`)
		case strings.HasSuffix(r.URL.Path, "/members"):
			_, _ = fmt.Fprint(w, `{"value":[]}`)
		case strings.HasSuffix(r.URL.Path, "/messages"):
			_, _ = fmt.Fprint(w, `{"value":[
				{"id":"first","createdDateTime":"2025-01-01T01:00:00Z","lastModifiedDateTime":"2025-01-01T01:00:00Z",
				 "eventDetail":{"@odata.type":"#microsoft.graph.callEndedEventMessageDetail","callId":"call-1","callDuration":"PT30M"}},
				{"id":"child","replyToId":"parent","createdDateTime":"2025-01-01T01:02:00Z","lastModifiedDateTime":"2025-01-01T01:02:00Z","body":{"contentType":"text","content":"reply"}},
				{"id":"parent","createdDateTime":"2025-01-01T01:01:00Z","lastModifiedDateTime":"2025-01-01T01:01:00Z","body":{"contentType":"text","content":"parent"}},
				{"id":"last","createdDateTime":"2025-01-01T02:00:00Z","lastModifiedDateTime":"2025-01-01T02:00:00Z",
				 "eventDetail":{"@odata.type":"#microsoft.graph.callEndedEventMessageDetail","callId":"call-2","callDuration":"PT30M"}}
			]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	queue := &recordingEnqueuer{}
	imp := NewImporter(st, NewClient(srv.URL, func(context.Context) (string, error) { return "synthetic", nil }, 1000))
	sum, err := imp.Import(t.Context(), ImportOptions{Email: "owner@example.test", EmbedEnqueuer: queue})
	require.ErrorContains(t, err, "meeting note blocked")
	require.EqualValues(t, 4, sum.MessagesAdded)
	run, err := st.GetLatestSync(sum.SourceID)
	require.NoError(t, err)
	require.Equal(t, store.SyncStatusFailed, run.Status)
	state, err := LoadSyncState(run.CursorBefore.String)
	require.NoError(t, err)
	require.Empty(t, state.ChatCursor("meeting"))

	var ids []int64
	for _, key := range []string{"first", "child", "parent", "last"} {
		ids = append(ids, messageIDBySourceMessageID(t, st, chatSourceMessageID("meeting", key)))
	}
	require.ElementsMatch(t, ids, queue.ids)
	var parent int64
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT reply_to_message_id FROM messages WHERE id=?`, ids[1]).Scan(&parent))
	require.Equal(t, ids[2], parent)
	require.Positive(t, messageIDBySourceMessageID(t, st, "call:meeting:last"))
}
