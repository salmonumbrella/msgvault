package whatsapp

import (
	"context"
	"database/sql"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportAndroidCrossChatKeys(t *testing.T) {
	ctx := t.Context()
	path := createGroupParticipantsImportFixture(t, func(db *sql.DB) {
		_, err := db.ExecContext(ctx, `
			INSERT INTO message (_id, chat_row_id, key_id, message_type, text_data) VALUES
				(101, 10, 'shared', 0, 'first chat'),
				(102, 10, '', 0, 'no key'),
				(103, 10, 'system-key', 0, 'also used by a system event'),
				(201, 20, 'shared', NULL, 'second chat'),
				(202, 20, 'message-second-group', 0, 'same chat update'),
				(203, 20, 'system-key', 7, 'system event'),
				(204, 20, '', 0, 'no key');
		`)
		require.NoError(t, err)
	})
	st := testutil.NewTestStore(t)
	progress := &importProgressRecorder{}
	summary, err := NewImporter(st, progress).Import(ctx, path, ImportOptions{
		Phone: "+12025550123", BatchSize: 1,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(9), summary.MessagesProcessed)
	assert.Equal(t, int64(3), summary.MessagesAdded)
	assert.Equal(t, int64(6), summary.MessagesSkipped)
	assert.Equal(t, int64(1), summary.Errors)
	assert.Equal(t, []string{"messages skipped on Android because their IDs occur in multiple chats: 3"}, progress.errors)

	stored, err := st.StoredMessagesContext(ctx, summary.SourceID, "whatsapp_json",
		[]string{"shared", "system-key", "message-incoming", "message-second-group"})
	require.NoError(t, err)
	assert.NotContains(t, stored, "shared")
	assert.NotContains(t, stored, "system-key")
	assert.Contains(t, stored, "message-incoming")
	assert.Equal(t, "same chat update", stored["message-second-group"].Snippet.String)

	// The first message exhausts the limit before any shared key is read.
	limited := &importProgressRecorder{}
	summary, err = NewImporter(testutil.NewTestStore(t), limited).Import(ctx, path, ImportOptions{
		Phone: "+12025550123", Limit: 1,
	})
	require.NoError(t, err)
	assert.Equal(t, int64(1), summary.MessagesAdded)
	assert.Zero(t, summary.MessagesSkipped)
	assert.Zero(t, summary.Errors)
	assert.Empty(t, limited.errors)
}

func TestImportAndroidCrossChatKeysOnRerunWithHiddenOriginal(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	progress := &importProgressRecorder{}
	imp := NewImporter(st, progress)
	opts := ImportOptions{Phone: "+12025550123", BatchSize: 1}
	first, err := imp.Import(ctx, createGroupParticipantsImportFixture(t, nil), opts)
	require.NoError(t, err)
	require.Zero(t, first.Errors)
	before, err := st.StoredMessagesContext(ctx, first.SourceID, "whatsapp_json", []string{"message-incoming"})
	require.NoError(t, err)
	require.Contains(t, before, "message-incoming")

	path := createGroupParticipantsImportFixture(t, func(db *sql.DB) {
		_, err := db.ExecContext(ctx, `
			UPDATE chat SET hidden = 1 WHERE _id = 10;
			INSERT INTO chat VALUES (30, 3, 0, NULL, 3000);
			INSERT INTO message (_id, chat_row_id, key_id, text_data) VALUES
				(101, 30, 'other-chat-reply', 'quotes the second chat'),
				(102, 30, 'ambiguous-reply', 'quotes a shared key'),
				(199, 20, 'local-reply', 'quotes this chat before the target is read'),
				(202, 20, CAST('message-incoming' AS BLOB), 'different chat');
			CREATE TABLE message_quoted (message_row_id INTEGER, key_id TEXT);
			INSERT INTO message_quoted VALUES
				(101, 'message-second-group'), (102, 'message-incoming'), (199, 'message-second-group');
		`)
		require.NoError(t, err)
	})
	second, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	require.Equal(t, first.SourceID, second.SourceID)
	assert.Equal(t, int64(1), second.MessagesSkipped)
	assert.Equal(t, int64(1), second.Errors)
	assert.Equal(t, []string{"messages skipped on Android because their IDs occur in multiple chats: 1"}, progress.errors)
	after, err := st.StoredMessagesContext(ctx, second.SourceID, "whatsapp_json",
		[]string{"message-incoming", "message-second-group", "other-chat-reply", "ambiguous-reply", "local-reply"})
	require.NoError(t, err)
	require.Len(t, after, 5)
	assert.Equal(t, before["message-incoming"].ConversationID, after["message-incoming"].ConversationID)
	assert.Equal(t, before["message-incoming"].Snippet, after["message-incoming"].Snippet)
	assert.Equal(t, after["message-second-group"].ID, after["other-chat-reply"].ReplyToMessageID.Int64)
	assert.False(t, after["ambiguous-reply"].ReplyToMessageID.Valid)
	assert.Equal(t, after["message-second-group"].ID, after["local-reply"].ReplyToMessageID.Int64)
}

type cancelAfterSkip struct {
	importProgressRecorder

	cancel context.CancelFunc
}

func (p *cancelAfterSkip) OnProgress(_, _, skipped int64) {
	if skipped > 0 {
		p.cancel()
	}
}

func TestImportAndroidCrossChatKeysCancelAfterSkip(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	path := createGroupParticipantsImportFixture(t, func(db *sql.DB) {
		_, err := db.ExecContext(ctx, "UPDATE message SET key_id = 'shared'")
		require.NoError(t, err)
	})
	progress := &cancelAfterSkip{cancel: cancel}
	_, err := NewImporter(testutil.NewTestStore(t), progress).Import(ctx, path, ImportOptions{
		Phone: "+12025550123", BatchSize: 1,
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, []string{"messages skipped on Android because their IDs occur in multiple chats: 1"}, progress.errors)
}
