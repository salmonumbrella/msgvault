package whatsapp

import (
	"encoding/base64"
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func checkImportedEdit(t *testing.T, st *store.Store, key string, edited bool, timestamp int64) {
	t.Helper()
	var id int64
	var marked bool
	require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind(
		"SELECT id, is_edited FROM messages WHERE source_message_id = ?"), key).Scan(&id, &marked))
	assert.Equal(t, edited, marked, key)
	raw, err := st.GetMessageRawContext(t.Context(), id)
	require.NoError(t, err)
	var evidence struct {
		Edited    bool  `json:"edited"`
		Timestamp int64 `json:"edited_timestamp"`
	}
	require.NoError(t, json.Unmarshal(raw, &evidence))
	assert.Equal(t, timestamp, evidence.Timestamp, key)
	assert.Equal(t, edited, evidence.Edited || evidence.Timestamp > 0, key)
	assert.NotContains(t, string(raw), "secret")
	assert.NotContains(t, string(raw), "CgZzZWNyZXRA")
}

func TestImportAndroidEditInfo(t *testing.T) {
	path := createGroupParticipantsImportFixture(t, nil)
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	run := func() {
		t.Helper()
		summary, err := imp.Import(t.Context(), path, ImportOptions{Phone: "+12025550123"})
		require.NoError(t, err)
		require.Zero(t, summary.Errors)
		assertStoreCount(t, st.DB(), "messages", 2)
	}
	run()
	checkImportedEdit(t, st, "message-incoming", false, 0)
	execAppleFixture(t, path, `
		CREATE TABLE message_edit_info (other INTEGER);
		INSERT INTO message_edit_info VALUES (100);
	`)
	run()
	checkImportedEdit(t, st, "message-incoming", false, 0)

	execAppleFixture(t, path, `
		DROP TABLE message_edit_info;
		CREATE TABLE message_edit_info (message_row_id INTEGER, edited_timestamp INTEGER, extra TEXT);
		INSERT INTO message_edit_info VALUES
			(100, 1700000002000, 'secret'), (100, 1700000001000, NULL), (100, 'invalid', NULL);
		UPDATE message SET text_data = 'edited body' WHERE _id = 100;
	`)
	run()
	checkImportedEdit(t, st, "message-incoming", true, 1700000002000)
	checkImportedEdit(t, st, "message-second-group", false, 0)
	assert.Equal(t, "edited body", appleBodyText(t, st, "message-incoming"))
	run()
	checkImportedEdit(t, st, "message-incoming", true, 1700000002000)

	execAppleFixture(t, path, `
		UPDATE message SET text_data = NULL WHERE _id = 100;
		ALTER TABLE message_edit_info DROP COLUMN edited_timestamp;
		INSERT INTO message_edit_info (message_row_id) VALUES (200);
	`)
	run()
	checkImportedEdit(t, st, "message-second-group", true, 0)
	assert.Equal(t, "edited body", appleBodyText(t, st, "message-incoming"))
}

func TestImportAppleEditInfo(t *testing.T) {
	path := createAppleMarkerFixture(t)
	execAppleFixture(t, path, `DELETE FROM ZWAMESSAGE WHERE Z_PK > 3`)
	st := testutil.NewTestStore(t)
	imp := NewImporter(st, nil)
	run := func() *ImportSummary {
		t.Helper()
		summary, err := imp.Import(t.Context(), path, appleTestOptions())
		require.NoError(t, err)
		require.Zero(t, summary.Errors)
		return summary
	}
	run()
	checkImportedEdit(t, st, "direct-in", false, 0)

	// Ignore the sent message's push name, malformed received data and
	// a receipt table without a payload column.
	execAppleFixture(t, path, `
		ALTER TABLE ZWAMESSAGE ADD COLUMN ZPUSHNAME TEXT;
		ALTER TABLE ZWAMESSAGE ADD COLUMN ZMESSAGEINFO INTEGER;
		CREATE TABLE ZWAMESSAGEINFO (Z_PK INTEGER PRIMARY KEY);
		UPDATE ZWAMESSAGE SET ZPUSHNAME = 'CgZzZWNyZXRAgNCV/7wx', ZMESSAGEINFO = 41, ZISFROMME = 2 WHERE Z_PK = 2;
		UPDATE ZWAMESSAGE SET ZISFROMME = NULL WHERE Z_PK = 1;
		UPDATE ZWAMESSAGE SET ZPUSHNAME = 'invalid!', Z_OPT = 2 WHERE Z_PK = 3;
		INSERT INTO ZWAMESSAGE (Z_PK, ZCHATSESSION, ZSTANZAID, ZISFROMME, ZMESSAGEDATE, ZTEXT, ZMESSAGETYPE, ZFROMJID, ZPUSHNAME)
		VALUES (11, 1, 'ordinary-in', 0, 700000011, 'ordinary', 0, '15555550101@s.whatsapp.net', 'CgRBbGV4IAE=');
		INSERT INTO ZWAMESSAGEINFO VALUES (42);
		INSERT INTO ZWAMESSAGE (Z_PK, ZCHATSESSION, ZSTANZAID, ZISFROMME, ZMESSAGEDATE, ZTEXT, ZMESSAGETYPE, ZFROMJID, ZMESSAGEINFO)
		VALUES (12, 1, 'ordinary-out', 1, 700000012, 'ordinary', 0, '', 42);
		INSERT INTO ZWAMESSAGEINFO VALUES (41);
	`)
	run()
	checkImportedEdit(t, st, "group-in", false, 0)
	checkImportedEdit(t, st, "ordinary-in", false, 0)

	// Received field 8 carries 1700000000000 after an unrelated string.
	// Neither edit changes the message row's Z_OPT.
	execAppleFixture(t, path, `
		ALTER TABLE ZWAMESSAGEINFO ADD COLUMN ZRECEIPTINFO BLOB;
		UPDATE ZWAMESSAGEINFO SET ZRECEIPTINFO = X'3A02080152020801' WHERE Z_PK = 42;
		UPDATE ZWAMESSAGE SET ZPUSHNAME = 'CgZzZWNyZXRAgNCV/7wx' WHERE Z_PK = 1;
		UPDATE ZWAMESSAGE SET ZMESSAGEINFO = 41 WHERE Z_PK = 3;
	`)
	assert.Equal(t, int64(1), run().MessagesUpdated)
	checkImportedEdit(t, st, "direct-in", true, 1700000000000)
	checkImportedEdit(t, st, "direct-out", false, 0)
	checkImportedEdit(t, st, "ordinary-out", false, 0)

	// Receipt field 10 contains a field 4 varint.
	execAppleFixture(t, path, `UPDATE ZWAMESSAGEINFO SET ZRECEIPTINFO = X'52072080d095ffbc31' WHERE Z_PK = 41`)
	assert.Equal(t, int64(1), run().MessagesUpdated)
	checkImportedEdit(t, st, "direct-out", true, 1700000000000)
	checkImportedEdit(t, st, "group-in", false, 0)
	assert.Zero(t, run().MessagesProcessed)
}

func TestAppleEditIndexVisitsOneChat(t *testing.T) {
	path := createAppleMarkerFixture(t)
	execAppleFixture(t, path, `
		ALTER TABLE ZWAMESSAGE ADD COLUMN ZPUSHNAME TEXT;
		UPDATE ZWAMESSAGE SET ZPUSHNAME = 'CgZzZWNyZXRAgNCV/7wx' WHERE Z_PK IN (1, 3, 6);
	`)
	db, err := openReadOnlyDatabase(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	index, err := indexAppleEdits(t.Context(), db)
	require.NoError(t, err)
	require.Equal(t, []int64{1}, index.rows[1])
	require.Equal(t, []int64{3}, index.rows[2])
	aggregates := map[int64]appleChatAggregate{1: {}, 2: {}, 4: {}}
	edits, err := fetchAppleEdits(t.Context(), db, index, 1, aggregates)
	require.NoError(t, err)
	assert.Equal(t, map[int64]int64{1: 1700000000000}, edits)
	assert.NotEqual(t, [32]byte{}, aggregates[1].Edits)
	assert.Equal(t, [32]byte{}, aggregates[2].Edits)
	assert.Equal(t, [32]byte{}, aggregates[4].Edits)
}

func TestAppleEditTimestamp(t *testing.T) {
	for _, tc := range []struct {
		name string
		sent bool
		data string
		want int64
	}{
		{"received decimal", false, "\x42\x0d1700000000000", 1700000000000},
		{"sent decimal", true, "\x52\x0f\x22\x0d1700000000000", 1700000000000},
		{"sent repeated field", true, "\x52\x0f\x22\x0d1700000000000\x52\x02\x28\x01", 1700000000000},
		{"zero", false, "\x40\x00", 0},
		{"negative", true, "\x52\x04\x22\x02-1", 0},
		{"overflow", false, "\x40\xff\xff\xff\xff\xff\xff\xff\xff\xff\x01", 0},
		{"truncated push name", false, "\x40\x01\x80", 0},
		{"truncated receipt", true, "\x52\x02\x20\x01\x80", 0},
		{"truncated child", true, "\x52\x03\x20\x01\x80", 0},
		{"wrong field", true, "\x52\x02\x28\x01", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte(tc.data)
			if !tc.sent {
				data = []byte(base64.StdEncoding.EncodeToString(data))
			}
			assert.Equal(t, tc.want, appleEditTimestamp(tc.sent, data))
		})
	}
	t.Run("received unpadded", func(t *testing.T) {
		assert.Equal(t, int64(1700000000000), appleEditTimestamp(false, []byte("QIDQlf+8MQ")))
	})
}
