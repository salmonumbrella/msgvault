package whatsapp

import (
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
			INSERT INTO chat VALUES (30, 3, 1, NULL, 0);
			INSERT INTO message (_id, chat_row_id, key_id, message_type, text_data) VALUES
				(101, 10, 'shared', 0, 'first chat'),
				(201, 20, 'shared', NULL, 'second chat'),
				(202, 20, 'message-second-group', 0, 'same chat update'),
				(203, 20, 'message-incoming', 7, 'system event'),
				(301, 30, 'message-incoming', 0, 'hidden chat'),
				(102, 10, '', 0, 'no key'),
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
	assert.Equal(t, int64(8), summary.MessagesProcessed)
	assert.Equal(t, int64(3), summary.MessagesAdded)
	assert.Equal(t, int64(5), summary.MessagesSkipped)
	assert.Equal(t, int64(1), summary.Errors)
	assert.Equal(t, []string{"skipping 2 Android messages whose key IDs occur in multiple chats"}, progress.errors)

	stored, err := st.StoredMessagesContext(ctx, summary.SourceID, "whatsapp_json",
		[]string{"shared", "message-incoming", "message-second-group"})
	require.NoError(t, err)
	assert.NotContains(t, stored, "shared")
	assert.Contains(t, stored, "message-incoming")
	assert.Equal(t, "same chat update", stored["message-second-group"].Snippet.String)
}

func TestImportAndroidCrossChatKeysOnRerun(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	opts := ImportOptions{Phone: "+12025550123", BatchSize: 1}
	first, err := imp.Import(ctx, createGroupParticipantsImportFixture(t, nil), opts)
	require.NoError(t, err)
	require.Zero(t, first.Errors)
	before, err := st.StoredMessagesContext(ctx, first.SourceID, "whatsapp_json", []string{"message-incoming"})
	require.NoError(t, err)
	require.Contains(t, before, "message-incoming")

	path := createGroupParticipantsImportFixture(t, func(db *sql.DB) {
		_, err := db.ExecContext(ctx, `
			UPDATE message SET text_data = 'changed original' WHERE _id = 100;
			INSERT INTO message (_id, chat_row_id, key_id, text_data) VALUES
				(101, 10, 'other-chat-reply', 'quotes the second chat'),
				(102, 10, 'ambiguous-reply', 'quotes a shared key in its original chat'),
				(199, 20, 'local-reply', 'quotes this chat before the target is read'),
				(202, 20, 'message-incoming', 'different chat');
			CREATE TABLE message_quoted (message_row_id INTEGER, key_id TEXT);
			INSERT INTO message_quoted VALUES
				(101, 'message-second-group'), (102, 'message-incoming'), (199, 'message-second-group');
		`)
		require.NoError(t, err)
	})
	second, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	require.Equal(t, first.SourceID, second.SourceID)
	assert.Equal(t, int64(2), second.MessagesSkipped)
	assert.Equal(t, int64(1), second.Errors)
	after, err := st.StoredMessagesContext(ctx, second.SourceID, "whatsapp_json",
		[]string{"message-incoming", "message-second-group", "other-chat-reply", "ambiguous-reply", "local-reply"})
	require.NoError(t, err)
	require.Len(t, after, 5)
	assert.Equal(t, before["message-incoming"].ConversationID, after["message-incoming"].ConversationID)
	assert.Equal(t, before["message-incoming"].Snippet, after["message-incoming"].Snippet)
	assert.False(t, after["other-chat-reply"].ReplyToMessageID.Valid)
	assert.False(t, after["ambiguous-reply"].ReplyToMessageID.Valid)
	assert.Equal(t, after["message-second-group"].ID, after["local-reply"].ReplyToMessageID.Int64)
}
