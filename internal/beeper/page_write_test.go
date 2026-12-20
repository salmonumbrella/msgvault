package beeper

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBackfillPageWriteFailures(t *testing.T) {
	t.Parallel()
	for _, failure := range []string{"body", "commit"} {
		t.Run(failure, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeBeeper(t)
			chat := budgetTestChat("!page:example.test", 3, time.Now().Add(-48*time.Hour))
			chat.Msgs[2].LinkedMessageID = chat.Msgs[0].ID
			f.addChat(chat)
			srv := f.server()
			t.Cleanup(srv.Close)
			st := testutil.NewSQLiteTestStore(t)
			sourceID := newBeeperTestSource(t, st, "signal")
			convID, err := st.EnsureConversation(ctx, sourceID, chat.ID, "Page")
			require.NoError(t, err)
			run, err := st.StartSync(sourceID, sourceTypeBeeper)
			require.NoError(t, err)
			imp := NewImporter(st, NewClient(srv.URL, testToken, 10000)).scopedToSync(sourceID, run)
			state := NewSyncState()
			cc := &chatScope{chatID: chat.ID, sourceID: sourceID, convID: convID, syncID: run, state: state, cs: state.EnsureChat(chat.ID), opts: ImportOptions{AccountID: "signal", NoMedia: true}}
			var release func()
			if failure == "body" {
				release = failWritesWhen(t, st, "message_bodies", "INSERT", "NEW.message_id IN (SELECT id FROM messages WHERE source_message_id = '!page:example.test-1')")
			} else {
				// A deferred constraint permits every statement and fails only at commit.
				_, err = st.DB().ExecContext(ctx, `CREATE TABLE bad_page (id INTEGER REFERENCES messages(id) DEFERRABLE INITIALLY DEFERRED);
 CREATE TRIGGER fail_page AFTER INSERT ON messages BEGIN INSERT INTO bad_page VALUES (-1); END`)
				require.NoError(t, err)
				release = func() { _, err := st.DB().ExecContext(ctx, "DROP TRIGGER fail_page"); require.NoError(t, err) }
			}
			sum := &ImportSummary{}
			err = imp.backfillChat(ctx, cc, state, sum)
			require.Error(t, err)
			assert.Empty(t, cc.cs.Newest)
			assert.Empty(t, cc.cs.Oldest)
			assert.False(t, cc.cs.Done)
			found, err := st.MessageExistsBatchContext(ctx, sourceID, []string{chat.Msgs[0].ID, chat.Msgs[1].ID, chat.Msgs[2].ID})
			require.NoError(t, err)
			if failure == "body" {
				assert.Contains(t, found, chat.Msgs[0].ID)
				assert.Contains(t, found, chat.Msgs[2].ID)
				assert.NotContains(t, found, chat.Msgs[1].ID)
				assert.EqualValues(t, 2, sum.MessagesAdded)
			} else {
				assert.Empty(t, found)
				assert.Empty(t, cc.cs.PendingReplies)
				assert.Zero(t, sum.MessagesAdded)
				assert.Zero(t, sum.MessagesProcessed)
			}
			release()
			require.NoError(t, imp.backfillChat(ctx, cc, state, sum))
			assert.True(t, cc.cs.Done)
			assert.EqualValues(t, 3, sum.MessagesAdded)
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
	}, false, ids, sum))
	assert.EqualValues(t, 1, sum.MessagesAdded)
	assert.EqualValues(t, 1, sum.MessagesUpdated)
	refs, err := st.MessageBeeperAttachments(ctx, ids["edited"])
	require.NoError(t, err)
	assert.Empty(t, refs)
}
