package whatsapp

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportRevocationReportsRejectedTargets(t *testing.T) {
	for _, tc := range []struct {
		name, setup string
		apple       bool
	}{
		{"AndroidAmbiguous", `CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY);
   INSERT INTO message_revoked VALUES (100);
   UPDATE message SET message_type = 15 WHERE _id = 100;
   INSERT INTO message (_id, chat_row_id, key_id, message_type) VALUES (101, 10, 'message-incoming', 0);`, false},
		{"AndroidWrongConversation", `CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY);
   INSERT INTO message_revoked VALUES (100);
   UPDATE message SET chat_row_id = 20, message_type = 15 WHERE _id = 100;`, false},
		{"AppleWrongConversation", `UPDATE ZWAMESSAGE SET ZCHATSESSION = 2, ZMESSAGETYPE = 14, Z_OPT = Z_OPT + 1 WHERE Z_PK = 1;`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := createGroupParticipantsImportFixture(t, nil)
			if tc.apple {
				path = createAppleMarkerFixture(t)
				execAppleFixture(t, path, `DELETE FROM ZWAMESSAGE WHERE Z_PK <> 1`)
			}
			st := testutil.NewTestStore(t)
			progress := &importProgressRecorder{}
			imp := NewImporter(st, progress)
			_, err := imp.Import(t.Context(), path, appleTestOptions())
			require.NoError(t, err)
			progress.errors = nil
			execAppleFixture(t, path, tc.setup)
			summary, err := imp.Import(t.Context(), path, appleTestOptions())
			require.NoError(t, err)
			assert.Positive(t, summary.MessagesSkipped)
			assert.NotEmpty(t, progress.errors, "rejected revoke must be reported")
			if tc.name == "AndroidAmbiguous" {
				assert.Positive(t, summary.Errors)
			}
			if len(progress.errors) > 0 {
				if tc.name == "AndroidAmbiguous" {
					assert.Contains(t, strings.ToLower(strings.Join(progress.errors, " ")), "ambigu")
				} else {
					assert.Contains(t, strings.ToLower(strings.Join(progress.errors, " ")), "conversation")
				}
			}
		})
	}
}

func TestImportRevocationFatalErrorRefreshesConversationStats(t *testing.T) {
	for _, tc := range []struct {
		name, initial, change, added string
		apple                        bool
	}{
		{"Android", `DELETE FROM message WHERE _id = 100`, `INSERT INTO message VALUES (100, 10, 0, 'new-message', 3, 1700000000000, 1, 'new text', 0, 0);
   CREATE TABLE message_revoked (message_row_id INTEGER PRIMARY KEY); INSERT INTO message_revoked VALUES (200);
   UPDATE message SET message_type = 15 WHERE _id = 200;`, "new-message", false},
		{"Apple", `DELETE FROM ZWAMESSAGE WHERE Z_PK <> 2`, `INSERT INTO ZWAMESSAGE VALUES (1, 1, NULL, 'new-message', 0, 700000000, 'new text', 0, '15555550101@s.whatsapp.net', 1);
   UPDATE ZWAMESSAGE SET ZMESSAGETYPE = 14, Z_OPT = Z_OPT + 1 WHERE Z_PK = 2;`, "new-message", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := createGroupParticipantsImportFixture(t, nil)
			if tc.apple {
				path = createAppleMarkerFixture(t)
			}
			execAppleFixture(t, path, tc.initial)
			st := testutil.NewSQLiteTestStore(t)
			imp := NewImporter(st, nil)
			_, err := imp.Import(t.Context(), path, appleTestOptions())
			require.NoError(t, err)
			execAppleFixture(t, path, tc.change)
			_, err = st.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_revoke BEFORE UPDATE OF deleted_from_source_at ON messages
    WHEN NEW.deleted_from_source_at IS NOT NULL BEGIN SELECT RAISE(ABORT, 'revoke failure'); END`)
			require.NoError(t, err)
			_, err = imp.Import(t.Context(), path, appleTestOptions())
			require.ErrorContains(t, err, "revoke failure")
			var added, counted, stored int
			require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages WHERE source_message_id = ?`, tc.added).Scan(&added))
			require.Equal(t, 1, added, "new message committed before failure")
			require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COALESCE(SUM(message_count), 0) FROM conversations`).Scan(&counted))
			require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages`).Scan(&stored))
			assert.Equal(t, stored, counted, "conversation counts must include committed messages after failure")
		})
	}
}
