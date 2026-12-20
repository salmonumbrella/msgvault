package beeper

import (
	"bytes"
	"database/sql"
	"encoding/json/v2"
	"log/slog"
	"strings"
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
	chat := budgetTestChat("!receipts:beeper.local", 2, time.Now().UTC().Add(-time.Hour))
	for i := range chat.Msgs {
		m := &chat.Msgs[i]
		m.IsSender = true
		m.SenderID = "@me:beeper.local"
		m.SenderName = "Test User"
	}
	old, recent := &chat.Msgs[0], &chat.Msgs[1]
	originalBody := old.Text
	old.Timestamp = old.Timestamp.Add(-48 * time.Hour)
	recent.Seen = false
	recent.SendStatus = map[string]any{"status": "PENDING"}
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	syncChat := func() *ImportSummary {
		t.Helper()
		sum, err := imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true})
		require.NoError(t, err)
		return sum
	}
	sourceID := syncChat().SourceID
	ids, err := st.MessageExistsBatchContext(ctx, sourceID, []string{recent.ID, old.ID})
	require.NoError(t, err)
	require.Len(t, ids, 2)
	id, oldID := ids[recent.ID], ids[old.ID]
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

	// Repair missing observations even when raw bytes match. A stored
	// unknown send state must never appear as a provider report.
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, sql.NullString{String: `{"keep":true,"beeper_status":{"extension":{"future":42},"send_status":"private","send_observed_at":"2026-10-05T12:00:00Z"}}`, Valid: true}))
	assert.Nil(t, read(id))
	repair := syncChat()
	assert.EqualValues(t, 1, repair.MessagesUpdated)
	assert.Zero(t, repair.MessagesUnchanged)
	replay := syncChat()
	assert.Zero(t, replay.MessagesUpdated)
	assert.EqualValues(t, 1, replay.MessagesUnchanged)
	restored := read(id)
	require.NotNil(t, restored)
	require.NotNil(t, restored.SeenObservedAt)
	assert.Equal(t, new(false), restored.SeenByAny)

	old.AccountID = "foreign"
	old.Seen = true
	syncChat()
	assert.Nil(t, read(oldID))
	old.AccountID = ""
	old.Text = "older edit outside the window"
	recent.Seen = nil
	recent.SendStatus = map[string]any{"status": "SUCCESS", "error": "secret", "reason": "secret", "deliveredToUsers": []string{"hidden"}}
	assert.EqualValues(t, 2, syncChat().MessagesUpdated)
	metadata, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.NotContains(t, metadata.String, "secret")
	assert.NotContains(t, metadata.String, "hidden")
	delivered := read(id)
	require.NotNil(t, delivered)
	require.NotNil(t, delivered.SendObservedAt)
	assert.Equal(t, restored.SeenObservedAt, delivered.SeenObservedAt)
	assert.Equal(t, new(false), delivered.SeenByAny)
	assert.True(t, delivered.DeliveredToAny)
	require.NotNil(t, delivered.DeliveryObservedAt)
	assert.Equal(t, "SUCCESS", delivered.SendStatus)
	archivedOld := read(oldID)
	require.NotNil(t, archivedOld)
	assert.Equal(t, new(true), archivedOld.SeenByAny)

	recent.Seen = map[string]any{"hidden": "opaque", "another": false}
	recent.SendStatus = nil
	syncChat()
	seen := read(id)
	require.NotNil(t, seen)
	require.NotNil(t, seen.SeenObservedAt)
	assert.Equal(t, new(true), seen.SeenByAny)
	assert.Equal(t, delivered.SendObservedAt, seen.SendObservedAt)
	assert.Equal(t, delivered.DeliveryObservedAt, seen.DeliveryObservedAt)
	syncChat()
	assert.Equal(t, seen, read(id))
	metadata, err = st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.Contains(t, metadata.String, "keep")
	assert.Contains(t, metadata.String, "future")
	for _, private := range []string{"secret", "hidden", "opaque", "another"} {
		assert.NotContains(t, metadata.String, private)
	}

	f.resetRequests()
	engine := query.NewEngine(st.DB(), st.IsPostgreSQL())
	msg, err := engine.GetMessage(ctx, oldID)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, originalBody, msg.BodyText)
	assert.Equal(t, archivedOld, msg.BeeperStatus)
	window, err := st.GetConversationWindowContext(ctx, msg.ConversationID, id, 0, 0, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, window)
	require.Len(t, window.Messages, 1)
	assert.Equal(t, seen, window.Messages[0].BeeperStatus)
	assert.Empty(t, f.requests())

	// A future writer may reuse familiar fields with different meanings.
	const future = `{"beeper_status":{"version":2,"seen_by_any":false,"seen_observed_at":"2026-10-05T12:00:00Z","extra":42}}`
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, sql.NullString{String: future, Valid: true}))
	syncChat()
	assert.Nil(t, read(id))
	metadata, err = st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.JSONEq(t, future, metadata.String)
}

func TestBeeperReceiptReconciliationSkipsNonContentEvents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := recentChat()
	// Leave the newest message inside the window so ordinary sync visits the chat.
	older := chat.Msgs[:4]
	var keys []string
	for i := range older {
		m := &older[i]
		m.Timestamp = m.Timestamp.Add(-48 * time.Hour)
		m.IsSender, m.SenderID, m.SenderName, m.Seen = true, "@me:beeper.local", "Test User", false
		keys = append(keys, m.ID)
	}
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	older[0].IsHidden = true
	older[1].IsDeleted = true
	older[2].Type = "REACTION"
	for i := range older {
		older[i].Seen = true
	}
	_, err = imp.Import(ctx, opts)
	require.NoError(t, err)
	rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, keys)
	require.NoError(t, err)
	for i, key := range keys {
		status := store.ParseBeeperStatus(rows[key].Metadata.String)
		require.NotNil(t, status)
		assert.Equal(t, new(i == 3), status.SeenByAny, "only the ordinary message can gain a receipt (%s)", key)
	}
}

// serial: changes tailScanInterval.
func TestBeeperReceiptsQuietChatAndFullRecovery(t *testing.T) {
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.pageSize = 2
	now := time.Now().UTC().Truncate(time.Second)
	quiet := budgetTestChat("!quiet:beeper.local", 8, now.Add(-60*24*time.Hour))
	for i := range quiet.Msgs {
		m := &quiet.Msgs[i]
		m.IsSender, m.SenderID, m.SenderName, m.Seen = true, "@me:beeper.local", "Test User", false
	}
	f.addChat(quiet)
	f.addChat(budgetTestChat("!active:beeper.local", 1, now.Add(-time.Hour)))
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	run := func(full bool) *ImportSummary {
		t.Helper()
		sum, err := imp.Import(ctx, ImportOptions{AccountID: "signal", Full: full, NoMedia: true})
		require.NoError(t, err)
		require.Zero(t, sum.FetchErrors)
		require.Zero(t, sum.ChatsReopened)
		return sum
	}
	initial := run(false)
	require.True(t, latestBeeperState(t, imp).Chats[quiet.ID].Done)
	check := func(index int, want bool) {
		t.Helper()
		key := quiet.Msgs[index].ID
		rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, []string{key})
		require.NoError(t, err)
		status := store.ParseBeeperStatus(rows[key].Metadata.String)
		require.NotNil(t, status)
		assert.Equal(t, new(want), status.SeenByAny, "message %d", index)
	}
	for i := range quiet.Msgs {
		quiet.Msgs[i].Seen = true
	}
	run(false)
	check(7, false)

	// The bridge re-serves three old rows. Neither these nor the two
	// latest rows should require paging into the untouched middle.
	quiet.TailCountdown = true
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	f.resetRequests()
	assert.EqualValues(t, 5, run(false).MessagesUpdated)
	var requests []string
	for _, req := range f.requests() {
		if strings.HasPrefix(req, "/v1/chats/"+quiet.ID+"/messages") && !strings.Contains(req, "/messages/") {
			requests = append(requests, req)
		}
	}
	require.Len(t, requests, 2)
	assert.Contains(t, requests[0], "direction=before")
	assert.NotContains(t, requests[1], "cursor=")
	for i := range quiet.Msgs {
		check(i, i < 3 || i >= 6)
	}
	run(true)
	for i := range quiet.Msgs {
		check(i, true)
	}
}

// serial: changes tailScanInterval.
func TestBeeperReceiptQuietChatReopens(t *testing.T) {
	oldInterval := tailScanInterval
	t.Cleanup(func() { tailScanInterval = oldInterval })
	for _, retry := range []bool{false, true} {
		name := "same visit"
		if retry {
			name = "failed head retries"
		}
		t.Run(name, func(t *testing.T) {
			tailScanInterval = oldInterval
			ctx := t.Context()
			f := newFakeBeeper(t)
			f.pageSize = 2
			now := time.Now().UTC().Truncate(time.Second)
			quiet := budgetTestChat("!quiet:beeper.local", 4, now.Add(-60*24*time.Hour))
			for i := range quiet.Msgs {
				quiet.Msgs[i].SortKey += 100
			}
			head := &quiet.Msgs[len(quiet.Msgs)-1]
			head.IsSender, head.SenderID, head.SenderName, head.Seen = true, "@me:beeper.local", "Test User", false
			f.addChat(quiet)
			f.addChat(budgetTestChat("!active:beeper.local", 1, now.Add(-time.Hour)))
			imp, st, done := newTestImporter(t, f)
			t.Cleanup(done)
			opts := ImportOptions{AccountID: "signal", NoMedia: true}
			initial, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			require.True(t, latestBeeperState(t, imp).Chats[quiet.ID].Done)

			// Both ends change without advancing lastActivity.
			head.Seen = true
			older := quiet.Msgs[0]
			older.ID, older.SortKey, older.Timestamp = "older", 1, older.Timestamp.Add(-time.Hour)
			f.prependMsgs(quiet.ID, older)
			tailScanInterval = 0
			if retry {
				f.failMessageListCursor[quiet.ID] = ""
			}
			sum, err := imp.Import(ctx, opts)
			require.EqualValues(t, 1, sum.ChatsReopened)
			require.EqualValues(t, 1, sum.MessagesAdded)
			if retry {
				var partial *PartialSyncError
				require.ErrorAs(t, err, &partial)
				require.EqualValues(t, 1, sum.FetchErrors)
				require.NotEmpty(t, latestBeeperState(t, imp).TailScanStarted)
				require.True(t, latestBeeperState(t, imp).Chats[quiet.ID].Done)
				archived, lookupErr := st.MessageExistsBatchContext(ctx, initial.SourceID, []string{older.ID})
				require.NoError(t, lookupErr)
				require.Contains(t, archived, older.ID)

				tailScanInterval = oldInterval
				sum, err = imp.Import(ctx, opts)
				require.ErrorAs(t, err, &partial)
				require.EqualValues(t, 1, sum.FetchErrors)
				require.Zero(t, sum.MessagesAdded)
				require.Zero(t, sum.ChatsReopened)
				delete(f.failMessageListCursor, quiet.ID)
				sum, err = imp.Import(ctx, opts)
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, sum.MessagesUpdated)
			require.Zero(t, sum.FetchErrors)
			rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, []string{older.ID, head.ID})
			require.NoError(t, err)
			require.Contains(t, rows, older.ID)
			status := store.ParseBeeperStatus(rows[head.ID].Metadata.String)
			require.NotNil(t, status)
			assert.Equal(t, new(true), status.SeenByAny)
		})
	}
}

// serial: captures the store SQL trace.
func TestBeeperReceiptPageBatchesMetadata(t *testing.T) {
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := budgetTestChat("!receipts:beeper.local", 2, time.Now().UTC().Add(-time.Hour))
	for i := range chat.Msgs {
		m := &chat.Msgs[i]
		m.IsSender, m.SenderID, m.SenderName, m.Seen = true, "@me:beeper.local", "Test User", false
	}
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	store.ConfigureSQLLogging(store.SQLLogOptions{FullTrace: true})
	t.Cleanup(func() { store.ConfigureSQLLogging(store.SQLLogOptions{}) })
	var trace bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&trace, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })

	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	require.EqualValues(t, len(chat.Msgs), initial.MessagesAdded)
	rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, []string{chat.Msgs[0].ID, chat.Msgs[1].ID})
	require.NoError(t, err)
	for _, m := range chat.Msgs {
		status := store.ParseBeeperStatus(rows[m.ID].Metadata.String)
		require.NotNil(t, status)
		require.Equal(t, new(false), status.SeenByAny)
	}
	assert.NotContains(t, trace.String(), "SELECT metadata FROM messages WHERE id =")
	trace.Reset()

	// Both archived reports are unchanged and older than the cutoff.
	// One archive lookup and one metadata batch cover the entire page.
	cc := &chatScope{sourceID: initial.SourceID, chatID: chat.ID, opts: opts, cs: &ChatState{}}
	sum := &ImportSummary{}
	require.NoError(t, imp.reconcileChat(ctx, cc, time.Now(), false, sum))
	require.Zero(t, sum.FetchErrors)
	queries := strings.Count(trace.String(), `"msg":"sql`)
	require.Contains(t, trace.String(), "SELECT source_message_id, id, metadata FROM messages")
	assert.LessOrEqual(t, queries, 2)
}
