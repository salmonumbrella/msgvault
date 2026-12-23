package macoscalls

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMacOSCallRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.db")
	db, err := sql.Open("sqlite3", path)
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	_, err = db.ExecContext(t.Context(), `CREATE TABLE ZCALLRECORD(ZUNIQUE_ID,ZDATE TIMESTAMP,ZDURATION,ZORIGINATED,ZANSWERED,ZADDRESS,ZCALLTYPE,ZPARTICIPANTGROUPUUID);
INSERT INTO ZCALLRECORD VALUES
('a',700000000.25,82.5,1,0,CAST('+12025550123' AS BLOB),8,x'00112233445566778899aabbccddeeff'),
('bad','private',0,0,0,NULL,NULL,NULL),
('b',1,132.9,0,1,'Peer@example.com',16,NULL),
('c',1,NULL,0,0,'2025550123',1,NULL),
('d',1,122,NULL,1,'+1 (202) 555-0123',NULL,NULL),
('e',1,0,0,NULL,NULL,99,NULL)`)
	require.NoError(t, err)
	var skipped []int
	requests, err := Read(t.Context(), path, "owner@example.com", func(n int, field string) {
		skipped = append(skipped, n)
		assert.Equal(t, "ZDATE", field)
	})
	require.NoError(t, err)
	assert.Equal(t, []int{2}, skipped)
	require.Len(t, requests, 5)
	for i, want := range []struct {
		title   string
		seconds int32
	}{
		{"Outgoing FaceTime video call", 82}, {"Incoming FaceTime audio call", 132}, {"Incoming phone call (Not answered)", 0}, {"call (direction unknown)", 0}, {"Incoming call", 0},
	} {
		m := requests[i].Message
		assert.Equal(t, want.title, m.Title)
		if want.seconds == 0 {
			assert.Nil(t, m.CallConnectedSeconds)
		} else {
			require.NotNil(t, m.CallConnectedSeconds)
			assert.Equal(t, want.seconds, *m.CallConnectedSeconds)
		}
		assert.Contains(t, m.Metadata, "ZDISCONNECTED_CAUSE")
		assert.Nil(t, m.Metadata["ZDISCONNECTED_CAUSE"])
	}
	a := requests[0].Message
	assert.Equal(t, "2023-03-08T20:26:40.25Z", a.SentAt)
	assert.Equal(t, "Duration: 82.5 seconds", a.BodyText)
	assert.Equal(t, "00112233-4455-6677-8899-aabbccddeeff", a.Metadata["ZPARTICIPANTGROUPUUID"])
	require.Len(t, a.Recipients, 1)
	assert.Equal(t, "+12025550123", a.Recipients[0].Phone)
	assert.Equal(t, "peer@example.com", requests[1].Message.Sender.Email)
	assert.Equal(t, "2025550123", requests[2].Message.Sender.ID)
	unknown := requests[3].Message
	assert.Empty(t, unknown.Recipients)
	assert.Equal(t, "unknown:d", unknown.Sender.ID)
	assert.Equal(t, a.Conversation.ExternalID, unknown.Conversation.ExternalID)
	assert.Equal(t, "+1 (202) 555-0123", unknown.Metadata["ZADDRESS"])
	assert.Equal(t, "calls:peer@example.com", requests[1].Message.Conversation.ExternalID)
	assert.Equal(t, "unknown:e", requests[4].Message.Sender.ID)
	assert.Equal(t, "Unknown caller", requests[4].Message.Sender.Name)
}

func TestMacOSCallIdentity(t *testing.T) {
	email := strings.Repeat("a", 64) + "@" + strings.Repeat("b", 63) + ".example.com"
	row := map[string]any{"ZDATE": int64(1), "ZORIGINATED": int64(0), "ZUNIQUE_ID": "first", "ZNAME": "Caller"}
	first, bad := message(row, email)
	require.Empty(t, bad)
	assert.Equal(t, "Caller", first.Message.Sender.Name)
	row["ZUNIQUE_ID"] = "second"
	second, bad := message(row, email)
	require.Empty(t, bad)
	assert.NotEqual(t, first.Message.Sender.ID, second.Message.Sender.ID)
	assert.NotEqual(t, first.Message.Conversation.ExternalID, second.Message.Conversation.ExternalID)

	for field, want := range map[string]string{"ZUNIQUE_ID": "message.external_id", "ZNAME": "message.sender.name", "ZADDRESS": "message.conversation.external_id"} {
		old := row[field]
		row[field] = strings.Repeat("private", 50)
		_, bad := message(row, email)
		assert.Equal(t, want, bad)
		row[field] = old
	}
}
