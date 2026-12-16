package whatsapp

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportWhatsAppRevoked(t *testing.T) {
	for _, tc := range []struct {
		name, key, format, revoke, restore string
	}{
		{"Android", "message-incoming", "whatsapp_json", `
			CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY);
			INSERT INTO message_revoked VALUES (100);
			UPDATE message SET message_type = 15, text_data = NULL WHERE _id = 100;`, `
			DELETE FROM message_revoked;
			UPDATE message SET message_type = 0, text_data = 'restoredword' WHERE _id = 100;`},
		{"Apple", "direct-in", appleRawFormat, `
			UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 14, ZTEXT = NULL, Z_OPT = Z_OPT + 1 WHERE Z_PK = 1;`, `
			UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 7, ZTEXT = 'restoredword', Z_OPT = Z_OPT + 1 WHERE Z_PK = 1;`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			var path string
			if tc.name == "Apple" {
				path = createAppleMarkerFixture(t)
				execAppleFixture(t, path, `
					DELETE FROM ZWAMESSAGE WHERE Z_PK <> 1;
					UPDATE ZWAMESSAGE SET ZTEXT = 'originalword';`)
			} else {
				path = createGroupParticipantsImportFixture(t, nil)
				execAppleFixture(t, path, `
					DELETE FROM message WHERE _id <> 100;
					UPDATE message SET text_data = 'originalword';`)
			}
			st := testutil.NewTestStore(t)
			imp := NewImporter(st, nil)
			opts := appleTestOptions()
			run := func() *ImportSummary {
				t.Helper()
				summary, err := imp.Import(ctx, path, opts)
				require.NoError(t, err)
				require.Zero(t, summary.Errors)
				return summary
			}
			sourceID := run().SourceID
			read := func() store.StoredMessage {
				t.Helper()
				rows, err := st.StoredMessagesContext(ctx, sourceID, tc.format, []string{tc.key})
				require.NoError(t, err)
				require.Contains(t, rows, tc.key)
				return rows[tc.key]
			}
			original := read()
			require.NotEmpty(t, original.Raw)
			require.Equal(t, []string{tc.key}, appleSearchIDs(t, st, "originalword"))
			require.NoError(t, st.UpsertAttachment(ctx, original.ID, "sample.txt", "text/plain", "sample.txt", "abc", 3))

			execAppleFixture(t, path, tc.revoke)
			other := opts
			other.Phone = "+15555550199"
			unmatched, err := imp.Import(ctx, path, other)
			require.NoError(t, err)
			assert.Equal(t, int64(1), unmatched.MessagesAdded)
			assertFirstSeenRevoke(t, st, unmatched.SourceID, tc.format, tc.key)
			assert.False(t, read().DeletedFromSourceAt.Valid)
			assert.Equal(t, original.Raw, read().Raw)

			summary := run()
			revoked := read()
			require.True(t, revoked.DeletedFromSourceAt.Valid)
			assert.Equal(t, int64(1), summary.MessagesUpdated)
			assert.Equal(t, original.ID, revoked.ID)
			assert.Equal(t, original.Raw, revoked.Raw)
			assert.False(t, revoked.Snippet.Valid)
			empty, err := st.MessageContentMatchesContext(ctx, original.ID, sql.NullString{}, store.FTSDoc{})
			require.NoError(t, err)
			assert.True(t, empty)
			assert.Empty(t, appleSearchIDs(t, st, "originalword"))
			var count int
			require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(
				"SELECT COUNT(*) FROM attachments WHERE message_id = ?"), original.ID).Scan(&count))
			assert.Equal(t, 1, count)

			opts.Full = true
			assert.Zero(t, run().MessagesUpdated)
			assert.Equal(t, revoked.DeletedFromSourceAt, read().DeletedFromSourceAt)
			opts.Full = false
			execAppleFixture(t, path, tc.restore)
			run()
			live := read()
			assert.Equal(t, original.ID, live.ID)
			assert.False(t, live.DeletedFromSourceAt.Valid)
			assert.Equal(t, "restoredword", live.Snippet.String)
			assert.Equal(t, []string{tc.key}, appleSearchIDs(t, st, "restoredword"))
		})
	}
}

func TestImportAndroidRevocationEvidence(t *testing.T) {
	ctx := t.Context()
	path := createGroupParticipantsImportFixture(t, nil)
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	opts := appleTestOptions()
	opts.BatchSize = 1
	first, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	deleted := func(key string) bool {
		t.Helper()
		marked, err := st.MessageDeletedFromSourceContext(ctx, first.SourceID, key)
		require.NoError(t, err)
		return marked
	}
	execAppleFixture(t, path, `
		UPDATE message SET message_type = 15, text_data = NULL WHERE _id = 100;
		UPDATE message SET message_type = 64, text_data = NULL WHERE _id = 200;`)
	_, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.False(t, deleted("message-incoming"))
	assert.False(t, deleted("message-second-group"))

	execAppleFixture(t, path, `
		CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY, revoked_key_id TEXT);
		INSERT INTO message_revoked VALUES (100, NULL), (200, NULL), (300, 'unknown');
		UPDATE message SET chat_row_id = 20 WHERE _id = 100;
		INSERT INTO message (_id, chat_row_id, key_id, message_type, text_data) VALUES (300, 20, 'placeholder', 15, 'leakedrevoke');`)
	summary, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.False(t, deleted("message-incoming"), "same key in another chat")
	assert.True(t, deleted("message-second-group"))
	assert.Equal(t, int64(1), summary.MessagesUpdated)
	assert.Equal(t, int64(1), summary.MessagesAdded)
	firstSeen := assertFirstSeenRevoke(t, st, first.SourceID, "whatsapp_json", "unknown")
	rows, err := st.StoredMessagesContext(ctx, first.SourceID, "whatsapp_json", []string{"placeholder"})
	require.NoError(t, err)
	assert.Empty(t, rows)
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM messages").Scan(&count))
	assert.Equal(t, 3, count)

	// A competing live row on another page cannot disambiguate a revoke.
	execAppleFixture(t, path, `
		UPDATE message SET chat_row_id = 10 WHERE _id = 100;
		INSERT INTO message (_id, chat_row_id, key_id, message_type, text_data)
			VALUES (101, 10, 'message-incoming', 0, 'conflict');
		DELETE FROM message WHERE _id = 200;`)
	_, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Equal(t, "incoming group message", appleBodyText(t, st, "message-incoming"))
	assert.True(t, deleted("message-second-group"), "absence cannot restore a revoke")

	execAppleFixture(t, path, `DELETE FROM message_revoked WHERE message_row_id = 300;
		UPDATE message SET key_id = 'unknown', message_type = 0, text_data = 'restoredfirst' WHERE _id = 300;`)
	_, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assertFirstSeenRestore(t, st, first.SourceID, "whatsapp_json", "unknown", firstSeen.ID)
}

func TestImportAppleRevocationScope(t *testing.T) {
	ctx := t.Context()
	path := createAppleMarkerFixture(t)
	execAppleFixture(t, path, "DELETE FROM ZWAMESSAGE WHERE Z_PK > 3")
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	opts := appleTestOptions()
	first, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	execAppleFixture(t, path, `
		UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 14, ZTEXT = NULL, Z_OPT = 2;
		INSERT INTO ZWAMESSAGE (Z_PK, ZCHATSESSION, ZSTANZAID, ZMESSAGETYPE, ZTEXT)
			VALUES (4, 2, 'group-in', 0, 'ambiguous'), (5, 1, 'unknown', 14, 'leakedrevoke');`)
	opts.After = time.Unix(1700000000, 0)
	filtered, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Zero(t, filtered.MessagesUpdated)
	opts = appleTestOptions()
	opts.Limit = 1
	for _, key := range []string{"direct-in", "direct-out"} {
		summary, err := imp.Import(ctx, path, opts)
		require.NoError(t, err)
		assert.Equal(t, int64(1), summary.MessagesUpdated)
		marked, err := st.MessageDeletedFromSourceContext(ctx, first.SourceID, key)
		require.NoError(t, err)
		assert.True(t, marked)
	}
	assert.Equal(t, "group prototype text", appleBodyText(t, st, "group-in"))
	assert.Equal(t, []string{"group-in"}, appleSearchIDs(t, st, "prototype"))

	execAppleFixture(t, path, `
		DELETE FROM ZWAMESSAGE WHERE Z_PK = 4;
		UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 15, ZTEXT = 'sticker', Z_OPT = Z_OPT + 1 WHERE Z_PK = 3;
		UPDATE ZWAMESSAGE SET ZCHATSESSION = 2, ZMESSAGETYPE = 0, ZTEXT = 'wrong chat', Z_OPT = Z_OPT + 1 WHERE Z_PK = 1;`)
	summary, err := imp.Import(ctx, path, appleTestOptions())
	require.NoError(t, err)
	assert.Zero(t, summary.MessagesUpdated)
	assert.Equal(t, "group prototype text", appleBodyText(t, st, "group-in"))
	marked, err := st.MessageDeletedFromSourceContext(ctx, first.SourceID, "direct-in")
	require.NoError(t, err)
	assert.True(t, marked)
	firstSeen := assertFirstSeenRevoke(t, st, first.SourceID, appleRawFormat, "unknown")
	execAppleFixture(t, path, `UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 0, ZTEXT = 'restoredfirst', Z_OPT = Z_OPT + 1 WHERE Z_PK = 5;`)
	_, err = imp.Import(ctx, path, appleTestOptions())
	require.NoError(t, err)
	assertFirstSeenRestore(t, st, first.SourceID, appleRawFormat, "unknown", firstSeen.ID)
}

func assertFirstSeenRevoke(t *testing.T, st *store.Store, sourceID int64, format, key string) store.StoredMessage {
	t.Helper()
	rows, err := st.StoredMessagesContext(t.Context(), sourceID, format, []string{key})
	require.NoError(t, err)
	require.Contains(t, rows, key)
	row := rows[key]
	assert.True(t, row.DeletedFromSourceAt.Valid)
	assert.False(t, row.Snippet.Valid)
	empty, err := st.MessageContentMatchesContext(t.Context(), row.ID, sql.NullString{}, store.FTSDoc{})
	require.NoError(t, err)
	assert.True(t, empty)
	assert.Empty(t, appleSearchIDs(t, st, "leakedrevoke"))
	return row
}

func assertFirstSeenRestore(t *testing.T, st *store.Store, sourceID int64, format, key string, id int64) {
	t.Helper()
	rows, err := st.StoredMessagesContext(t.Context(), sourceID, format, []string{key})
	require.NoError(t, err)
	require.Contains(t, rows, key)
	assert.Equal(t, id, rows[key].ID)
	assert.False(t, rows[key].DeletedFromSourceAt.Valid)
	assert.Equal(t, "restoredfirst", rows[key].Snippet.String)
	assert.Equal(t, []string{key}, appleSearchIDs(t, st, "restoredfirst"))
}

func TestImportAndroidRevocationWriteFailure(t *testing.T) {
	ctx := t.Context()
	path := createGroupParticipantsImportFixture(t, nil)
	execAppleFixture(t, path, "DELETE FROM message WHERE _id <> 100")
	st := testutil.NewSQLiteTestStore(t)
	imp := NewImporter(st, nil)
	opts := appleTestOptions()
	first, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	read := func() store.StoredMessage {
		t.Helper()
		rows, err := st.StoredMessagesContext(ctx, first.SourceID, "whatsapp_json", []string{"message-incoming"})
		require.NoError(t, err)
		return rows["message-incoming"]
	}
	original := read()
	execAppleFixture(t, path, `
		CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY);
		INSERT INTO message_revoked VALUES (100);
		UPDATE message SET message_type = 15, text_data = NULL;`)
	_, err = st.DB().ExecContext(ctx, `
		CREATE TRIGGER reject_snippet BEFORE UPDATE OF snippet ON messages
		BEGIN SELECT RAISE(ABORT, 'snippet failure'); END;`)
	require.NoError(t, err)
	_, err = imp.Import(ctx, path, opts)
	require.ErrorContains(t, err, "snippet failure")
	assert.Equal(t, original, read())
	assert.Equal(t, "incoming group message", appleBodyText(t, st, "message-incoming"))
	_, err = st.DB().ExecContext(ctx, "DROP TRIGGER reject_snippet")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, `CREATE TRIGGER reject_mark BEFORE UPDATE OF deleted_from_source_at ON messages
 WHEN NEW.deleted_from_source_at IS NOT NULL BEGIN SELECT RAISE(ABORT, 'mark failure'); END;`)
	require.NoError(t, err)
	_, err = imp.Import(ctx, path, opts)
	require.ErrorContains(t, err, "mark failure")
	assert.Equal(t, original, read())
	assert.Equal(t, "incoming group message", appleBodyText(t, st, "message-incoming"))
	_, err = st.DB().ExecContext(ctx, "DROP TRIGGER reject_mark")
	require.NoError(t, err)
	_, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	revoked := read()
	require.True(t, revoked.DeletedFromSourceAt.Valid)

	execAppleFixture(t, path, "UPDATE message SET message_type = 0, text_data = 'restoredword'")
	_, err = st.DB().ExecContext(ctx, `CREATE TRIGGER reject_clear BEFORE UPDATE OF deleted_from_source_at ON messages
 WHEN NEW.deleted_from_source_at IS NULL BEGIN SELECT RAISE(ABORT, 'clear failure'); END;`)
	require.NoError(t, err)
	_, err = imp.Import(ctx, path, opts)
	require.ErrorContains(t, err, "clear failure")
	assert.Equal(t, revoked, read())
	assert.Empty(t, appleSearchIDs(t, st, "restoredword"))
	_, err = st.DB().ExecContext(ctx, "DROP TRIGGER reject_clear")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, `
		CREATE TRIGGER reject_raw BEFORE INSERT ON message_raw
		BEGIN SELECT RAISE(ABORT, 'raw failure'); END;`)
	require.NoError(t, err)
	summary, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Equal(t, int64(1), summary.Errors)
	assert.Equal(t, revoked, read())
	assert.Empty(t, appleSearchIDs(t, st, "restoredword"))
}

func TestImportAndroidSeparateRevokedKey(t *testing.T) {
	ctx := t.Context()
	path := createGroupParticipantsImportFixture(t, nil)
	execAppleFixture(t, path, "DELETE FROM message WHERE _id <> 100")
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	opts := appleTestOptions()
	first, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	execAppleFixture(t, path, `CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY, revoked_key_id TEXT);
 UPDATE message SET chat_row_id = 20, key_id = 'placeholder', message_type = 15, text_data = NULL WHERE _id = 100;
 INSERT INTO message_revoked VALUES (100, 'message-incoming');`)
	summary, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Zero(t, summary.MessagesUpdated)
	marked, err := st.MessageDeletedFromSourceContext(ctx, first.SourceID, "message-incoming")
	require.NoError(t, err)
	assert.False(t, marked)
	execAppleFixture(t, path, `UPDATE message SET chat_row_id = 10 WHERE _id = 100;
 INSERT INTO message (_id, chat_row_id, key_id, message_type, text_data)
 VALUES (101, 10, 'message-incoming', 0, 'conflicting live row');`)
	summary, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Zero(t, summary.MessagesUpdated)
	marked, err = st.MessageDeletedFromSourceContext(ctx, first.SourceID, "message-incoming")
	require.NoError(t, err)
	assert.False(t, marked)
	assert.Equal(t, "incoming group message", appleBodyText(t, st, "message-incoming"))
	execAppleFixture(t, path, "DELETE FROM message WHERE _id = 101")
	summary, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Equal(t, int64(1), summary.MessagesUpdated)
	marked, err = st.MessageDeletedFromSourceContext(ctx, first.SourceID, "message-incoming")
	require.NoError(t, err)
	assert.True(t, marked)
}

func TestImportAppleRepeatedRevokes(t *testing.T) {
	ctx := t.Context()
	path := createAppleMarkerFixture(t)
	execAppleFixture(t, path, "DELETE FROM ZWAMESSAGE WHERE Z_PK <> 1")
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	opts := appleTestOptions()
	first, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	execAppleFixture(t, path, `UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 14, ZTEXT = NULL, Z_OPT = Z_OPT + 1 WHERE Z_PK = 1;
 INSERT INTO ZWAMESSAGE (Z_PK, ZCHATSESSION, ZSTANZAID, ZMESSAGETYPE, Z_OPT) VALUES (100, 2, 'direct-in', 14, 1);`)
	summary, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Positive(t, summary.Errors)
	marked, err := st.MessageDeletedFromSourceContext(ctx, first.SourceID, "direct-in")
	require.NoError(t, err)
	assert.False(t, marked)
	execAppleFixture(t, path, "UPDATE ZWAMESSAGE SET ZCHATSESSION = 1, Z_OPT = Z_OPT + 1 WHERE Z_PK = 100")
	summary, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	assert.Zero(t, summary.Errors)
	assert.Equal(t, int64(1), summary.MessagesUpdated)
	marked, err = st.MessageDeletedFromSourceContext(ctx, first.SourceID, "direct-in")
	require.NoError(t, err)
	assert.True(t, marked)
}

func TestImportAppleRestoreClearFailure(t *testing.T) {
	ctx := t.Context()
	path := createAppleMarkerFixture(t)
	execAppleFixture(t, path, "DELETE FROM ZWAMESSAGE WHERE Z_PK <> 1")
	st := testutil.NewSQLiteTestStore(t)
	imp := NewImporter(st, nil)
	opts := appleTestOptions()
	first, err := imp.Import(ctx, path, opts)
	require.NoError(t, err)
	execAppleFixture(t, path, `UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 14, ZTEXT = NULL, Z_OPT = Z_OPT + 1 WHERE Z_PK = 1`)
	_, err = imp.Import(ctx, path, opts)
	require.NoError(t, err)
	read := func() store.StoredMessage {
		t.Helper()
		rows, err := st.StoredMessagesContext(ctx, first.SourceID, appleRawFormat, []string{"direct-in"})
		require.NoError(t, err)
		return rows["direct-in"]
	}
	revoked := read()
	require.True(t, revoked.DeletedFromSourceAt.Valid)
	execAppleFixture(t, path, `UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 7, ZTEXT = 'restoredword', Z_OPT = Z_OPT + 1 WHERE Z_PK = 1`)
	_, err = st.DB().ExecContext(ctx, `CREATE TRIGGER reject_clear BEFORE UPDATE OF deleted_from_source_at ON messages
 WHEN NEW.deleted_from_source_at IS NULL BEGIN SELECT RAISE(ABORT, 'clear failure'); END;`)
	require.NoError(t, err)
	_, err = imp.Import(ctx, path, opts)
	require.ErrorContains(t, err, "clear failure")
	assert.Equal(t, revoked, read())
	assert.Empty(t, appleSearchIDs(t, st, "restoredword"))
}
