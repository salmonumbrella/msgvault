package beeper

import (
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func scopedPageImporter(t *testing.T, st *store.Store, chat *fakeChat) (*Importer, *chatScope) {
	t.Helper()
	f := newFakeBeeper(t)
	f.addChat(chat)
	srv := f.server()
	t.Cleanup(srv.Close)
	sourceID := newBeeperTestSource(t, st, "signal")
	convID, err := st.EnsureConversation(t.Context(), sourceID, chat.ID, "Page")
	require.NoError(t, err)
	run, err := st.StartSync(sourceID, sourceTypeBeeper)
	require.NoError(t, err)
	imp := NewImporter(st, NewClient(srv.URL, testToken, 10000)).scopedToSync(sourceID, run)
	state := NewSyncState()
	cc := &chatScope{chatID: chat.ID, sourceID: sourceID, convID: convID, syncID: run, state: state, cs: state.EnsureChat(chat.ID), opts: ImportOptions{AccountID: "signal", NoMedia: true}}
	return imp, cc
}

func TestBackfillPageFollowsParticipantMerge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	chat := budgetTestChat("!merged-page:example.test", 2, time.Now().Add(-48*time.Hour))
	chat.Participants[1]["phoneNumber"] = "+12025550123"
	// Backfill prepares the newest message first. The older sender's phone
	// then merges the bare owner shared by both identifiers.
	first := &chat.Msgs[1]
	first.SenderID, first.SenderName = "@me:beeper.local", "Test User"
	first.Mentions = []string{first.SenderID}
	first.Reactions = []map[string]any{{"id": first.SenderID, "participantID": first.SenderID, "reactionKey": "👍", "emoji": true}}
	imp, cc := scopedPageImporter(t, st, chat)
	detail, err := imp.client.GetChat(ctx, chat.ID)
	require.NoError(t, err)
	imp.res.accountID = chat.AccountID
	old, err := imp.res.resolveUser(ctx, &detail.Participants.Items[0].User)
	require.NoError(t, err)
	other := chat.Msgs[0].SenderID
	require.NoError(t, st.SetParticipantIdentifierContext(ctx, old, participantIdentifierType, imp.res.identifierForUser(other)))
	require.NoError(t, imp.res.useMessageRoster(ctx, cc.sourceID, detail, true, false))

	err = imp.backfillChat(ctx, cc, cc.state, &ImportSummary{})
	winner := participantForBeeperUser(t, st, other)
	require.NotEqual(t, old, winner)
	require.NoError(t, err)
	assert.True(t, cc.cs.Done)
	assert.NotEmpty(t, cc.cs.Newest)
	var sender, mention, reaction int64
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`
		SELECT m.sender_id, mr.participant_id, r.participant_id FROM messages m
		JOIN message_recipients mr ON mr.message_id = m.id AND mr.recipient_type = 'mention'
		JOIN reactions r ON r.message_id = m.id
		WHERE m.source_id = ? AND m.source_message_id = ?`), cc.sourceID, first.ID).Scan(&sender, &mention, &reaction))
	assert.Equal(t, winner, sender)
	assert.Equal(t, winner, mention)
	assert.Equal(t, winner, reaction)
}

func TestBackfillPageWriteFailures(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"body", "commit", "savepoint", "rekey"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			chat := budgetTestChat("!page:example.test", 3, time.Now().Add(-48*time.Hour))
			chat.Msgs[2].LinkedMessageID = chat.Msgs[0].ID
			st := testutil.NewSQLiteTestStore(t)
			imp, cc := scopedPageImporter(t, st, chat)
			sourceID, state := cc.sourceID, cc.state
			sum := &ImportSummary{}
			var release func()
			if failure == "rekey" {
				require.NoError(t, imp.backfillChat(ctx, cc, state, sum))
				_, err := st.DB().ExecContext(ctx, `UPDATE messages SET source_message_id = 'msgvault-invalidated:1' WHERE source_message_id = '!page:example.test-1'`)
				require.NoError(t, err)
				*cc.cs = ChatState{}
				cc.opts.hasInvalidatedMessages = true
				*sum = ImportSummary{}
			}
			switch failure {
			case "savepoint":
				// Deny the first auxiliary release, but allow subsequent cleanup.
				denied := false
				sqliteAuthorizerRefresher(t, st, func(action int, op, _, _ string) int {
					if !denied && action == sqlite3.SQLITE_SAVEPOINT && op == "RELEASE" {
						denied = true
						return sqlite3.SQLITE_DENY
					}
					return sqlite3.SQLITE_OK
				})()
				release = func() { assert.True(t, denied) }
			case "body":
				release = failWritesWhen(t, st, "message_bodies", "INSERT", "NEW.message_id IN (SELECT id FROM messages WHERE source_message_id = '!page:example.test-1')")
			default:
				// A deferred constraint permits every statement and fails only at commit.
				_, err := st.DB().ExecContext(ctx, `CREATE TABLE bad_page (id INTEGER REFERENCES messages(id) DEFERRABLE INITIALLY DEFERRED);
 CREATE TRIGGER fail_page AFTER INSERT ON messages BEGIN INSERT INTO bad_page VALUES (-1); END;
 CREATE TRIGGER fail_update AFTER UPDATE OF snippet ON messages BEGIN INSERT INTO bad_page VALUES (-1); END`)
				require.NoError(t, err)
				release = func() {
					_, err := st.DB().ExecContext(ctx, "DROP TRIGGER fail_page; DROP TRIGGER fail_update")
					require.NoError(t, err)
				}
			}
			err := imp.backfillChat(ctx, cc, state, sum)
			require.Error(t, err)
			assert.Empty(t, cc.cs.Newest)
			assert.Empty(t, cc.cs.Oldest)
			assert.False(t, cc.cs.Done)
			found, err := st.MessageExistsBatchContext(ctx, sourceID, []string{chat.Msgs[0].ID, chat.Msgs[1].ID, chat.Msgs[2].ID})
			require.NoError(t, err)
			switch failure {
			case "body":
				assert.Contains(t, found, chat.Msgs[0].ID)
				assert.Contains(t, found, chat.Msgs[2].ID)
				assert.NotContains(t, found, chat.Msgs[1].ID)
				assert.EqualValues(t, 2, sum.MessagesAdded)
			case "rekey":
				assert.NotContains(t, found, chat.Msgs[1].ID)
				var count int
				require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM messages WHERE source_message_id = 'msgvault-invalidated:1'`).Scan(&count))
				assert.Equal(t, 1, count)
			default:
				assert.Empty(t, found)
				assert.Empty(t, cc.cs.PendingReplies)
				assert.Zero(t, sum.MessagesAdded)
				assert.Zero(t, sum.MessagesProcessed)
			}
			release()
			require.NoError(t, imp.backfillChat(ctx, cc, state, sum))
			assert.True(t, cc.cs.Done)
			if failure == "rekey" {
				assert.EqualValues(t, 3, sum.MessagesUpdated)
			} else {
				assert.EqualValues(t, 3, sum.MessagesAdded)
			}
		})
	}
}

func TestPageClearsMediaRemovedByLaterEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	sourceID := newBeeperTestSource(t, st, "signal")
	convID, err := st.EnsureConversation(ctx, sourceID, "!edit:example.test", "Edit")
	require.NoError(t, err)
	imp := NewImporter(st, nil)
	cc := &chatScope{sourceID: sourceID, convID: convID, cs: &ChatState{}, opts: ImportOptions{NoMedia: true}}
	sum := &ImportSummary{}
	ids := make(map[string]int64)
	require.NoError(t, imp.processPage(ctx, cc, []*Message{
		{ID: "edited", Attachments: []Attachment{{ID: "mxc://example.test/asset", Type: "img"}}},
		{ID: "edited", Text: "removed"},
	}, pageMode{}, ids, sum))
	assert.EqualValues(t, 1, sum.MessagesAdded)
	assert.EqualValues(t, 1, sum.MessagesUpdated)
	refs, err := st.MessageBeeperAttachments(ctx, ids["edited"])
	require.NoError(t, err)
	assert.Empty(t, refs)
}

func TestPageRetriesEmptyMediaReplacement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewSQLiteTestStore(t)
	ch := mediaChat()
	ch.Msgs[0].Attachments = nil
	ch.Msgs[0].Text = "refreshed"
	imp, cc := scopedPageImporter(t, st, ch)
	sum := &ImportSummary{}
	ids := make(map[string]int64)
	require.NoError(t, imp.processPage(ctx, cc, []*Message{{ID: "p0", Attachments: []Attachment{{ID: "mxc://example.test/photo", Type: "img"}}}}, pageMode{}, ids, sum))
	failWritesWhen(t, st, "attachments", "DELETE", "(SELECT snippet FROM messages WHERE id = OLD.message_id) = 'removed'")
	require.NoError(t, imp.processPage(ctx, cc, []*Message{{ID: "p0", Text: "removed"}, {ID: "rx", Type: "REACTION", LinkedMessageID: "p0"}}, pageMode{refresh: true}, ids, sum))
	assert.EqualValues(t, 1, sum.Errors)
	assert.EqualValues(t, 1, sum.ReactionsRefreshed)
	assert.Empty(t, cc.cs.Unfinished)
	refs, err := st.MessageBeeperAttachments(ctx, ids["p0"])
	require.NoError(t, err)
	assert.Empty(t, refs)
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT attachment_count FROM messages WHERE source_message_id = 'p0'`).Scan(&count))
	assert.Zero(t, count)
}

func TestReactionTargetReusesBatchMiss(t *testing.T) {
	t.Parallel()
	f := newFakeBeeper(t)
	ch := mediaChat()
	f.addChat(ch)
	srv := f.server()
	t.Cleanup(srv.Close)
	st := testutil.NewSQLiteTestStore(t)
	imp := NewImporter(st, NewClient(srv.URL, testToken, 10000))
	cc := &chatScope{chatID: ch.ID, cs: &ChatState{}, opts: ImportOptions{AccountID: "signal"}}
	sqliteAuthorizerRefresher(t, st, func(action int, table, _, _ string) int {
		if action == sqlite3.SQLITE_READ && table == "messages" {
			return sqlite3.SQLITE_DENY
		}
		return sqlite3.SQLITE_OK
	})()
	target, ok, err := imp.reactionTarget(t.Context(), cc, &Message{LinkedMessageID: "p0"}, map[string]int64{}, &ImportSummary{})
	require.NoError(t, err)
	require.True(t, ok)
	require.NotNil(t, target)
	assert.Equal(t, "p0", target.ID)
}

func TestReactionBudgetStopPersistsPrefix(t *testing.T) {
	t.Parallel()
	st := testutil.NewSQLiteTestStore(t)
	sourceID := newBeeperTestSource(t, st, "signal")
	convID, err := st.EnsureConversation(t.Context(), sourceID, "!budget:example.test", "Budget")
	require.NoError(t, err)
	client := NewClient("http://beeper.test", testToken, 10000)
	client.http.Transport = handlerTransport(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	imp := NewImporter(st, client)
	cc := &chatScope{chatID: "!budget:example.test", sourceID: sourceID, convID: convID, cs: &ChatState{Newest: "before"}, opts: ImportOptions{AccountID: "signal"}}
	synctest.Test(t, func(t *testing.T) {
		cc.opts.StopAt = time.Now().Add(time.Second)
		sum := &ImportSummary{}
		err := imp.processPage(t.Context(), cc, []*Message{{ID: "first", Text: "prepared"}, {ID: "rx", Type: "REACTION", LinkedMessageID: "target"}}, pageMode{refresh: true}, map[string]int64{}, sum)
		require.ErrorIs(t, err, errRetryPage)
		assert.True(t, sum.Stopped)
		assert.EqualValues(t, 1, sum.MessagesAdded)
		assert.Equal(t, "before", cc.cs.Newest)
	})
}
