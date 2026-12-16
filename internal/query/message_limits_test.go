package query

import (
	"database/sql"
	"encoding/json/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/dbtest"
	"go.kenn.io/msgvault/internal/testutil/imessageblob"
)

// Native DuckDB tables exercise the production sqlite_scan SQL reader without
// requiring extension downloads. Their text/blob types match scanned SQLite.
func TestBoundedDuckDBMessageDetails(t *testing.T) {
	dbtest.SkipIfPostgres(t, "DuckDB fixtures run on DuckDB only")
	t.Parallel()
	requirements := require.New(t)

	db, err := sql.Open("duckdb", "")
	requirements.NoError(err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	_, err = db.ExecContext(t.Context(), `
 CREATE SCHEMA sqlite_db;
 CREATE TABLE sqlite_db.sources (id BIGINT, source_type VARCHAR, identifier VARCHAR);
 INSERT INTO sqlite_db.sources VALUES (1, 'test', 'fixture');
 CREATE TABLE sqlite_db.import_message_links (message_id BIGINT, target_source VARCHAR, target_id VARCHAR);
 CREATE TABLE sqlite_db.messages (id BIGINT, source_id BIGINT, source_message_id VARCHAR, rfc822_message_id VARCHAR, conversation_id BIGINT, subject VARCHAR, message_type VARCHAR, snippet VARCHAR, sent_at TIMESTAMP, received_at TIMESTAMP, size_estimate BIGINT, has_attachments BOOLEAN, hidden_text_present BOOLEAN NOT NULL DEFAULT FALSE, is_from_me BOOLEAN, deleted_from_source_at TIMESTAMP, deleted_at TIMESTAMP, delete_batch_id BIGINT, sender_id BIGINT, metadata VARCHAR);
 CREATE TABLE sqlite_db.conversations (id BIGINT, source_conversation_id VARCHAR, title VARCHAR, conversation_type VARCHAR);
 CREATE TABLE sqlite_db.message_bodies (message_id BIGINT, body_text VARCHAR, body_html VARCHAR);
 CREATE TABLE sqlite_db.message_raw (message_id BIGINT, raw_data BLOB, raw_format VARCHAR, compression VARCHAR);
 CREATE TABLE sqlite_db.participants (id BIGINT, email_address VARCHAR, phone_number VARCHAR, display_name VARCHAR);
 CREATE TABLE sqlite_db.participant_identifiers (participant_id BIGINT, identifier_type VARCHAR, identifier_value VARCHAR);
 CREATE TABLE sqlite_db.message_recipients (message_id BIGINT, participant_id BIGINT, recipient_type VARCHAR, display_name VARCHAR, email_address VARCHAR, is_relayed BOOLEAN NOT NULL DEFAULT FALSE);
 CREATE TABLE sqlite_db.labels (id BIGINT, name VARCHAR);
 CREATE TABLE sqlite_db.message_labels (message_id BIGINT, label_id BIGINT);
 CREATE TABLE sqlite_db.attachments (id BIGINT, message_id BIGINT, filename VARCHAR, mime_type VARCHAR, size BIGINT, content_hash VARCHAR, storage_path VARCHAR, source_attachment_id VARCHAR);
 INSERT INTO sqlite_db.messages (id, source_id, source_message_id, conversation_id, has_attachments) VALUES (1,1,'fixture',1,false);
 INSERT INTO sqlite_db.conversations (id, source_conversation_id, title, conversation_type) VALUES (1,'fixture-thread','Fixture thread','email_thread');`)
	requirements.NoError(err)
	body := strings.Repeat("é", 17)
	_, err = db.ExecContext(t.Context(), `INSERT INTO sqlite_db.message_bodies VALUES (1, ?, '')`, body)
	requirements.NoError(err)
	t.Run("text", func(t *testing.T) {
		for _, limit := range []int64{32, 34} {
			ctx := WithMessageByteLimit(t.Context(), limit)
			detail, err := getMessageByQueryShared(ctx, db, noopRebind, nil, "sqlite_db.", "m.id = ?", 1)
			if limit == 32 {
				require.ErrorIs(t, err, ErrOriginalMessageTooLarge)
				continue
			}
			require.NoError(t, err)
			assert.Equal(t, body, detail.BodyText)
			assert.Equal(t, "email_thread", detail.ConversationType)
		}
	})
	raw := []byte("Subject: Fixture\r\n\r\nSynthetic body.")
	_, err = db.ExecContext(t.Context(), `INSERT INTO sqlite_db.message_raw VALUES (1, ?, 'mime', NULL)`, raw)
	requirements.NoError(err)
	t.Run("raw", func(t *testing.T) {
		for _, limit := range []int64{16, 64} {
			got, err := getMessageRawShared(WithMessageByteLimit(t.Context(), limit), db, noopRebind, "sqlite_db.", 1, "mime")
			if limit == 16 {
				require.ErrorIs(t, err, ErrOriginalMessageTooLarge)
				continue
			}
			require.NoError(t, err)
			assert.Equal(t, raw, got)
		}
	})

	t.Run("optional iMessage history", func(t *testing.T) {
		summary := imessageblob.RevisionBlob(t, imessageblob.OriginalParts{"0": {"lo": 0, "le": 1}}, imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("recorded")}}})
		raw, err := json.Marshal(map[string]any{"message_summary_info": summary, "body_note": "Note"})
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), "UPDATE sqlite_db.messages SET message_type = 'imessage' WHERE id = 1")
		require.NoError(t, err)
		for _, tc := range []struct {
			format string
			limit  int64
			want   bool
		}{
			{"mime", 1024, false}, {"imessage_json", 34, false}, {"imessage_json", 1024, true},
		} {
			_, err = db.ExecContext(t.Context(), "UPDATE sqlite_db.message_raw SET raw_data = ?, raw_format = ? WHERE message_id = 1", raw, tc.format)
			require.NoError(t, err)
			detail, err := getMessageByQueryShared(WithMessageByteLimit(t.Context(), tc.limit), db, noopRebind, nil, "sqlite_db.", "m.id = ?", 1)
			require.NoError(t, err)
			assert.Equal(t, body, detail.BodyText)
			if tc.want {
				assert.Equal(t, "Note", detail.BodyNote)
				require.Len(t, detail.EditHistory, 1)
				assert.Equal(t, []string{"recorded"}, detail.EditHistory[0].Versions)
			} else {
				assert.Empty(t, detail.EditHistory)
				assert.Empty(t, detail.BodyNote)
			}
		}
	})
	t.Run("sms MIME fallback", func(t *testing.T) {
		_, err := db.ExecContext(t.Context(), "UPDATE sqlite_db.messages SET message_type = 'sms' WHERE id = 1")
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), "UPDATE sqlite_db.message_bodies SET body_text = '' WHERE message_id = 1")
		require.NoError(t, err)
		_, err = db.ExecContext(t.Context(), "UPDATE sqlite_db.message_raw SET raw_data = ?, raw_format = 'mime' WHERE message_id = 1", []byte("Content-Type: text/plain\r\n\r\nSynthetic SMS body."))
		require.NoError(t, err)
		detail, err := getMessageByQueryShared(t.Context(), db, noopRebind, nil, "sqlite_db.", "m.id = ?", 1)
		require.NoError(t, err)
		assert.Equal(t, "Synthetic SMS body.", detail.BodyText)
		_, err = db.ExecContext(t.Context(), "UPDATE sqlite_db.message_raw SET raw_data = ?, raw_format = 'imessage_json' WHERE message_id = 1", []byte(`{"body":"secret raw JSON"}`))
		require.NoError(t, err)
		detail, err = getMessageByQueryShared(t.Context(), db, noopRebind, nil, "sqlite_db.", "m.id = ?", 1)
		require.NoError(t, err)
		assert.Empty(t, detail.BodyText)
	})

}
