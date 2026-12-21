package beeper

import (
	"database/sql"
	"encoding/json/v2"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperReportedStatus(t *testing.T) {
	t.Parallel()
	cc := &chatScope{opts: ImportOptions{AccountID: "signal"}}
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
		assert.Equal(t, tc.want, cc.reportedStatus(&msg), "%s", tc.fields)
		msg.IsSender = false
		assert.Empty(t, cc.reportedStatus(&msg))
	}
}

func outgoingReceipt(m *fakeMsg) {
	m.IsSender, m.SenderID, m.SenderName, m.Seen = true, "@me:beeper.local", "Test User", false
}

func TestBeeperReceiptReconciliation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := budgetTestChat("!receipts:beeper.local", 2, time.Now().UTC().Add(-time.Hour))
	for i := range chat.Msgs {
		outgoingReceipt(&chat.Msgs[i])
	}
	old, recent := &chat.Msgs[0], &chat.Msgs[1]
	old.Seen = nil
	originalBody := old.Text
	old.Timestamp = old.Timestamp.Add(-48 * time.Hour)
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

	// Full sync revisits older messages even outside the reconcile window.
	old.Seen = false
	_, err = imp.Import(ctx, ImportOptions{AccountID: "signal", Full: true, NoMedia: true})
	require.NoError(t, err)
	full := read(oldID)
	require.NotNil(t, full)
	assert.Equal(t, new(false), full.SeenByAny)
}

func TestBeeperReceiptReadsRejectOtherSource(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSourceContext(ctx, "gmail", "synthetic@example.test")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(ctx, source.ID, "chat", "Synthetic")
	require.NoError(t, err)
	id, err := st.UpsertMessageContext(ctx, &store.Message{
		SourceID: source.ID, ConversationID: conv, SourceMessageID: "item",
		MessageType: "beeper", IsFromMe: true,
	})
	require.NoError(t, err)
	const metadata = `{"beeper_status":{"seen_by_any":true,"seen_observed_at":"2026-10-05T12:00:00Z"}}`
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, sql.NullString{String: metadata, Valid: true}))
	require.NotNil(t, store.ParseBeeperStatus(metadata))

	msg, err := st.GetMessageContext(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Nil(t, msg.BeeperStatus)
	window, err := st.GetConversationWindowContext(ctx, conv, id, 0, 0, nil, nil)
	require.NoError(t, err)
	require.Len(t, window.Messages, 1)
	assert.Nil(t, window.Messages[0].BeeperStatus)

	engine := query.NewEngine(st.DB(), st.IsPostgreSQL())
	detail, err := engine.GetMessage(ctx, id)
	require.NoError(t, err)
	require.NotNil(t, detail)
	assert.Nil(t, detail.BeeperStatus)
	reader, ok := engine.(query.OriginalMessageReader)
	require.True(t, ok)
	thread, err := reader.ListThread(ctx, query.ThreadQuery{MessageRef: query.MessageRef{ID: id}})
	require.NoError(t, err)
	require.Len(t, thread.Messages, 1)
	assert.Nil(t, thread.Messages[0].BeeperStatus)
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
		outgoingReceipt(m)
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

func TestBeeperReceiptPageUpdates(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := budgetTestChat("!receipts:beeper.local", 2, time.Now().UTC().Add(-time.Hour))
	for i := range chat.Msgs {
		outgoingReceipt(&chat.Msgs[i])
	}
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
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
	// Both archived reports are unchanged and older than the cutoff.
	// One archive lookup includes metadata for the entire page.
	cc := &chatScope{sourceID: initial.SourceID, chatID: chat.ID, opts: opts, cs: &ChatState{}}
	sum := &ImportSummary{}
	require.NoError(t, imp.reconcileChat(ctx, cc, time.Now(), sum))
	require.Zero(t, sum.FetchErrors)
	assert.Zero(t, sum.MessagesUpdated)

	t.Run("changed reports", func(t *testing.T) {
		for i := range chat.Msgs {
			chat.Msgs[i].Seen = true
			sum := &ImportSummary{}
			require.NoError(t, imp.reconcileChat(t.Context(), cc, time.Now(), sum))
			require.EqualValues(t, 1, sum.MessagesUpdated)
			metadata, err := st.GetMessageMetadataContext(t.Context(), rows[chat.Msgs[i].ID].ID)
			require.NoError(t, err)
			status := store.ParseBeeperStatus(metadata.String)
			require.NotNil(t, status)
			assert.Equal(t, new(true), status.SeenByAny)
		}
	})

	t.Run("reconnected row", func(t *testing.T) {
		m := &Message{ID: chat.Msgs[0].ID}
		id := rows[m.ID].ID
		existing := map[string]store.MessageMetadataRecord{m.ID: {}}
		for _, sender := range []bool{false, true} {
			m.IsSender = sender
			_, err := imp.refreshStatus(t.Context(), cc, existing, m, id)
			require.NoError(t, err)
			assert.Zero(t, existing[m.ID].ID)
		}
		m.Seen = []byte("true")
		_, err := imp.refreshStatus(t.Context(), cc, existing, m, id)
		require.NoError(t, err)
		assert.Equal(t, id, existing[m.ID].ID)
	})

	t.Run("unarchived reaction target", func(t *testing.T) {
		// The floor keeps this target out of the archive.
		target := chat.Msgs[0]
		target.ID = "unarchived"
		f.appendMsg(chat.ID, target)
		scope := *cc
		scope.cs = &ChatState{ReconcileAfter: time.Now().UTC().Format(time.RFC3339Nano)}
		reaction := &Message{Type: "REACTION", LinkedMessageID: target.ID}
		existing := make(map[string]store.MessageMetadataRecord)
		require.NoError(t, imp.refreshReactionTarget(t.Context(), &scope, reaction, existing, sum))
		assert.Empty(t, existing)
		assert.Zero(t, sum.MessagesAdded)
	})
}

func TestBeeperReceiptReconciliationRepeatedID(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := budgetTestChat("!repeat:beeper.local", 1, time.Now().UTC().Add(-time.Hour))
	outgoingReceipt(&chat.Msgs[0])
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	a := chat.Msgs[0]
	archive := func() store.StoredMessage {
		t.Helper()
		rows, err := st.StoredMessagesContext(ctx, initial.SourceID, rawArchiveFormat, []string{a.ID})
		require.NoError(t, err)
		require.Contains(t, rows, a.ID)
		return rows[a.ID]
	}
	before := archive()
	// The fake serves newest first. B changes the archived A, then A returns.
	b := a
	b.SortKey, b.Text, b.Seen = a.SortKey+1, "intermediate edit", true
	chat.Msgs = []fakeMsg{a, b}
	cc := &chatScope{sourceID: initial.SourceID, convID: before.ConversationID, chatID: chat.ID, opts: opts, cs: &ChatState{}}
	sum := &ImportSummary{}
	require.NoError(t, imp.reconcileChat(ctx, cc, a.Timestamp.Add(-time.Minute), sum))
	require.EqualValues(t, 2, sum.MessagesUpdated)
	after := archive()
	assert.JSONEq(t, string(before.Raw), string(after.Raw))
	msg, err := st.GetMessageContext(ctx, before.ID)
	require.NoError(t, err)
	require.NotNil(t, msg)
	assert.Equal(t, a.Text, msg.BodyText)
	require.NotNil(t, msg.BeeperStatus)
	assert.Equal(t, new(false), msg.BeeperStatus.SeenByAny)
}

func TestBeeperReceiptReconciliationLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.pageSize = 2
	base := time.Now().UTC().Add(-time.Hour)
	chat := budgetTestChat("!limit:beeper.local", 4, base)
	var ids []string
	for i := range chat.Msgs {
		outgoingReceipt(&chat.Msgs[i])
		ids = append(ids, chat.Msgs[i].ID)
	}
	f.addChat(chat)
	imp, st, done := newTestImporter(t, f)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, ids)
	require.NoError(t, err)
	// The first two archived messages have matching raw bytes but no
	// projection. The next page predates the cutoff and has delayed reports.
	for _, id := range ids[2:] {
		require.NoError(t, st.SetMessageMetadataContext(ctx, rows[id].ID, sql.NullString{}))
	}
	for i := range 2 {
		chat.Msgs[i].Seen = true
	}
	opts.Limit = 1
	for _, changes := range []int{4, 0} {
		f.resetRequests()
		cc := &chatScope{sourceID: initial.SourceID, chatID: chat.ID, opts: opts, cs: &ChatState{}}
		sum := &ImportSummary{}
		require.NoError(t, imp.reconcileChat(ctx, cc, chat.Msgs[2].Timestamp, sum))
		assert.EqualValues(t, changes, sum.MessagesUpdated)
		assert.EqualValues(t, changes, sum.MessagesProcessed)
		assert.Len(t, f.requests(), 2)
		rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, ids)
		require.NoError(t, err)
		for i, id := range ids {
			status := store.ParseBeeperStatus(rows[id].Metadata.String)
			require.NotNil(t, status)
			assert.Equal(t, new(i < 2), status.SeenByAny)
		}
	}
}

func TestBeeperReconciliationEventPageLimit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.pageSize = 1
	base := time.Now().UTC().Add(-time.Hour)
	chat := budgetTestChat("!events:beeper.local", 2, base)
	f.addChat(chat)
	imp, _, done := newTestImporter(t, f)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)

	opts.Limit = 1
	event := &chat.Msgs[1]
	check := func(processed int) {
		t.Helper()
		f.resetRequests()
		cc := &chatScope{sourceID: initial.SourceID, chatID: chat.ID, opts: opts, cs: &ChatState{}}
		sum := &ImportSummary{}
		require.NoError(t, imp.reconcileChat(ctx, cc, base, sum))
		assert.Len(t, f.requests(), 1)
		assert.EqualValues(t, processed, sum.MessagesProcessed)
	}
	event.IsHidden = true
	check(0)
	event.IsHidden = false
	event.Type = "REACTION"
	check(0)
	event.Type = "TEXT"
	event.IsDeleted = true
	check(1)
	check(1) // Replayed tombstone.
	event.ID = "unknown"
	check(1)
}

func TestBeeperReceiptOverlappingHistory(t *testing.T) {
	t.Parallel()
	for _, walk := range []string{"probe", "backfill"} {
		t.Run(walk, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeBeeper(t)
			chat := budgetTestChat("!overlap:beeper.local", 3, time.Now().UTC().Add(-time.Hour))
			for i := range chat.Msgs {
				outgoingReceipt(&chat.Msgs[i])
			}
			f.addChat(chat)
			imp, st, done := newTestImporter(t, f)
			t.Cleanup(done)
			opts := ImportOptions{AccountID: "signal", NoMedia: true}
			initial, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			a, b, c := chat.Msgs[0], chat.Msgs[1], chat.Msgs[2]
			ids := []string{a.ID, b.ID}
			rows, err := st.StoredMessagesContext(ctx, initial.SourceID, rawArchiveFormat, ids)
			require.NoError(t, err)
			require.Len(t, rows, 2)

			// Newest first: B A | A C | C B. A changes on the mixed
			// page and B changes on the wholly repeated terminal page.
			f.pageSize = 2
			chat.Msgs = []fakeMsg{b, c, c, a, a, b}
			for i := range chat.Msgs {
				chat.Msgs[i].SortKey = i
			}
			chat.Msgs[3].Seen, chat.Msgs[0].Seen = true, true
			f.resetRequests()
			state := latestBeeperState(t, imp)
			cs := &ChatState{Oldest: "6", OldestUncertain: true}
			cc := &chatScope{sourceID: initial.SourceID, convID: rows[a.ID].ConversationID, chatID: chat.ID, opts: opts, cs: cs, state: state}
			sum := &ImportSummary{}
			if walk == "probe" {
				cs.Done = true
				reopened, complete, err := imp.probeChatTail(ctx, cc, sum)
				require.NoError(t, err)
				assert.False(t, reopened)
				assert.True(t, complete)
				assert.EqualValues(t, 2, sum.MessagesUpdated)
			} else {
				require.NoError(t, imp.backfillChat(ctx, cc, state, sum))
				assert.EqualValues(t, 5, sum.MessagesUpdated)
			}
			assert.Len(t, f.requests(), 3)
			assert.True(t, cs.Done)
			assert.False(t, cs.OldestUncertain)
			assert.Equal(t, "2", cs.Oldest)
			updated, err := st.MessageMetadataBatch(ctx, initial.SourceID, ids)
			require.NoError(t, err)
			for _, id := range ids {
				status := store.ParseBeeperStatus(updated[id].Metadata.String)
				require.NotNil(t, status)
				assert.Equal(t, new(true), status.SeenByAny, id)
			}
		})
	}
}

func TestBeeperIdentityProbesLeaveReceiptsUnchanged(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newFakeBeeper(t)
	chat := budgetTestChat("!receipt-anchor:example.test", 1, time.Now().Add(-time.Hour))
	msg := &chat.Msgs[0]
	outgoingReceipt(msg)
	f.addChat(chat)
	imp, st := newHandlerTestImporter(t, f)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	state := latestBeeperState(t, imp)
	require.Len(t, state.Anchors, 1)
	require.Equal(t, msg.ID, state.Anchors[0].MessageID)
	metadata := func() sql.NullString {
		t.Helper()
		rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, []string{msg.ID})
		require.NoError(t, err)
		require.Contains(t, rows, msg.ID)
		return rows[msg.ID].Metadata
	}
	before := metadata()
	msg.Seen = true
	require.NoError(t, imp.verifyAnchors(ctx, 0, initial.SourceID, opts.AccountID, state))
	assert.Equal(t, before, metadata())
	require.NoError(t, imp.verifyAnchorsReadOnly(ctx, initial.SourceID, opts.AccountID, state))
	assert.Equal(t, before, metadata())
	require.NoError(t, imp.verifyArchivedSample(ctx, initial.SourceID, opts.AccountID, state, false))
	assert.Equal(t, before, metadata())

	msg.Timestamp = msg.Timestamp.Add(time.Hour)
	// The first mismatch pauses the source. A manual retry probes it read-only.
	for range 2 {
		_, err = imp.Import(ctx, opts)
		require.ErrorIs(t, err, ErrNeedsReanchor)
		assert.Equal(t, before, metadata())
	}
	state.Anchors = nil
	require.ErrorIs(t, imp.verifyAnchorsReadOnly(ctx, initial.SourceID, opts.AccountID, state), ErrNeedsReanchor)
	assert.Equal(t, before, metadata(), "archived sample verification must also leave receipts alone")
}

func TestBeeperTailReceiptBatchesMetadata(t *testing.T) {
	t.Parallel()
	testutil.SkipIfPostgres(t, "SQLite authorizer counts metadata reads")
	f := newFakeBeeper(t)
	chat := budgetTestChat("!receipt-page:example.test", 4, time.Now().Add(-48*time.Hour))
	for i := range chat.Msgs[:3] {
		outgoingReceipt(&chat.Msgs[i])
	}
	f.addChat(chat)
	imp, st := newHandlerTestImporter(t, f)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	chat.TailCountdown = true
	// The incoming fourth row must be ignored even with a receipt.
	for i := range chat.Msgs {
		chat.Msgs[i].Seen = true
	}
	cc := &chatScope{chatID: chat.ID, sourceID: initial.SourceID, opts: opts, cs: latestBeeperState(t, imp).Chats[chat.ID]}
	probe := func(want int64) {
		t.Helper()
		var sum ImportSummary
		reopened, complete, err := imp.probeChatTail(t.Context(), cc, &sum)
		require.NoError(t, err)
		require.False(t, reopened)
		require.True(t, complete)
		require.Equal(t, want, sum.MessagesUpdated)
		require.Equal(t, want, sum.MessagesProcessed)
		require.Zero(t, cc.messagesMoved)
	}
	probe(3)

	// On unchanged replay no guarded UPDATE reads metadata, only the page preload.
	reads := 0
	sqliteAuthorizerRefresher(t, st, func(action int, table, column, _ string) int {
		if action == sqlite3.SQLITE_READ && table == "messages" && column == "metadata" {
			reads++
		}
		return sqlite3.SQLITE_OK
	})()
	probe(0)
	assert.Equal(t, 1, reads)
}
