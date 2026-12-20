package beeper

import (
	"database/sql"
	"encoding/json/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
)

func TestBeeperReportedStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fields string
		want   store.BeeperStatus
	}{
		{`"seen":true`, store.BeeperStatus{SeenByAny: new(true)}},
		{`"seen":false`, store.BeeperStatus{SeenByAny: new(false)}},
		{`"seen":"opaque"`, store.BeeperStatus{SeenByAny: new(true)}},
		{`"seen":{"a":false,"b":"opaque"}`, store.BeeperStatus{SeenByAny: new(true)}},
		{`"seen":{"a":false,"b":false}`, store.BeeperStatus{SeenByAny: new(false)}},
		{`"seen":{"a":null,"b":false}`, store.BeeperStatus{}},
		{`"seen":{}`, store.BeeperStatus{}},
		{`"seen":"  "`, store.BeeperStatus{}},
		{`"seen":null,"sendStatus":42`, store.BeeperStatus{}},
		{`"seen":[],"sendStatus":{"status":"private","deliveredToUsers":[]}`, store.BeeperStatus{}},
		{`"sendStatus":{"status":"FAIL_PERMANENT","deliveredToUsers":["hidden",42]}`, store.BeeperStatus{SendStatus: "FAIL_PERMANENT"}},
		{`"sendStatus":{"status":{},"deliveredToUsers":["hidden"]}`, store.BeeperStatus{DeliveredToAny: true}},
		{`"sendStatus":{"status":"FAIL_RETRIABLE","error":"private","deliveredToUsers":[" "]}`, store.BeeperStatus{SendStatus: "FAIL_RETRIABLE"}},
	} {
		var msg Message
		require.NoError(t, json.Unmarshal([]byte(`{"isSender":true,`+tc.fields+`}`), &msg))
		assert.Equal(t, tc.want, reportedStatus(&msg), "%s", tc.fields)
		msg.IsSender = false
		assert.Empty(t, reportedStatus(&msg))
	}
}

func TestBeeperReceiptReconciliation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := recentChat()
	for i := range chat.Msgs {
		m := &chat.Msgs[i]
		m.IsSender = true
		m.SenderID = "@me:beeper.local"
		m.SenderName = "Test User"
	}
	old, recent := &chat.Msgs[0], &chat.Msgs[4]
	old.Timestamp = old.Timestamp.Add(-48 * time.Hour)
	recent.Seen = false
	recent.SendStatus = map[string]any{"status": "PENDING"}
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	syncChat := func() {
		t.Helper()
		_, err := imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true})
		require.NoError(t, err)
	}
	syncChat()
	lookup := func(m *fakeMsg) int64 {
		t.Helper()
		var id int64
		require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT id FROM messages WHERE source_message_id = ?"), m.ID).Scan(&id))
		return id
	}
	id, oldID := lookup(recent), lookup(old)
	read := func(id int64) *store.BeeperStatus {
		t.Helper()
		msg, err := st.GetMessageContext(ctx, id)
		require.NoError(t, err)
		return msg.BeeperStatus
	}
	assert.Nil(t, read(oldID))
	initial := read(id)
	require.NotNil(t, initial)
	assert.Equal(t, new(false), initial.SeenByAny)
	assert.Equal(t, "PENDING", initial.SendStatus)
	assert.Nil(t, initial.DeliveryObservedAt)

	// Simulate a pre-feature row with identical raw bytes and other metadata.
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, sql.NullString{String: `{"keep":true}`, Valid: true}))
	syncChat()
	restored := read(id)
	require.NotNil(t, restored)
	assert.Equal(t, new(false), restored.SeenByAny)

	old.AccountID = "foreign"
	old.Seen = true
	syncChat()
	assert.Nil(t, read(oldID))
	old.AccountID = ""
	old.Text = "older edit outside the window"
	recent.Seen = nil
	recent.SendStatus = map[string]any{"status": "SUCCESS", "error": "secret", "reason": "secret", "deliveredToUsers": []string{"hidden"}}
	syncChat()
	delivered := read(id)
	require.NotNil(t, delivered)
	assert.Equal(t, restored.SeenObservedAt, delivered.SeenObservedAt)
	assert.Equal(t, new(false), delivered.SeenByAny)
	assert.True(t, delivered.DeliveredToAny)
	assert.NotNil(t, delivered.DeliveryObservedAt)
	assert.Equal(t, "SUCCESS", delivered.SendStatus)
	archivedOld := read(oldID)
	require.NotNil(t, archivedOld)
	assert.Equal(t, new(true), archivedOld.SeenByAny)

	recent.Seen = map[string]any{"hidden": "opaque", "another": false}
	recent.SendStatus = nil
	syncChat()
	seen := read(id)
	require.NotNil(t, seen)
	assert.Equal(t, new(true), seen.SeenByAny)
	assert.Equal(t, delivered.SendObservedAt, seen.SendObservedAt)
	assert.Equal(t, delivered.DeliveryObservedAt, seen.DeliveryObservedAt)
	syncChat()
	assert.Equal(t, seen, read(id))
	metadata, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.Contains(t, metadata.String, "keep")
	for _, private := range []string{"secret", "hidden", "opaque", "another"} {
		assert.NotContains(t, metadata.String, private)
	}

	f.resetRequests()
	engine := query.NewEngine(st.DB(), st.IsPostgreSQL())
	msg, err := engine.GetMessage(ctx, oldID)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, "steady 0", msg.BodyText)
	assert.Equal(t, archivedOld, msg.BeeperStatus)
	window, err := st.GetConversationWindowContext(ctx, msg.ConversationID, id, 0, 0, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, window)
	require.Len(t, window.Messages, 1)
	assert.Equal(t, seen, window.Messages[0].BeeperStatus)
	assert.Empty(t, f.requests())
}
