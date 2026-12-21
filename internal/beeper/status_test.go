package beeper

import (
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"golang.org/x/time/rate"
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
	thread, err := reader.ListThread(ctx, query.ThreadQuery{ID: id})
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

func TestBeeperReceiptCursorWrap(t *testing.T) {
	cs := &ChatState{Oldest: "oldest"}
	page := &ListMessagesOutput{Items: []Message{{ID: "one"}}, HasMore: true, OldestCursor: "next"}
	assert.Equal(t, "next", nextReceiptCursor(page, "current", cs))
	assert.Empty(t, nextReceiptCursor(page, "next", cs))
	page.OldestCursor = "oldest"
	assert.Empty(t, nextReceiptCursor(page, "current", cs))
	page.OldestCursor = "next"
	page.HasMore = false
	assert.Empty(t, nextReceiptCursor(page, "current", cs))
	page.HasMore = true
	page.Items = nil
	assert.Empty(t, nextReceiptCursor(page, "current", cs))
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptDailyRotation(t *testing.T) {
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.pageSize = 2
	chat := budgetTestChat("!receipt-rotation:example.test", 8, time.Now().UTC().Add(-60*24*time.Hour))
	for i := range chat.Msgs {
		outgoingReceipt(&chat.Msgs[i])
	}
	f.addChat(chat)
	f.addChat(budgetTestChat("!discovery:example.test", 1, time.Now().UTC().Add(-time.Hour)))
	imp, st, done := newTestImporter(t, f)
	imp.client.limiter.SetLimit(rate.Inf)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	chat.Msgs[3].Seen = true
	require.NoError(t, st.MarkMessageDeletedContext(ctx, initial.SourceID, chat.Msgs[3].ID))
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	for range 2 {
		_, err = imp.Import(ctx, opts)
		require.NoError(t, err)
	}
	rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, []string{chat.Msgs[3].ID})
	require.NoError(t, err)
	status := store.ParseBeeperStatus(rows[chat.Msgs[3].ID].Metadata.String)
	require.NotNil(t, status)
	assert.Equal(t, new(true), status.SeenByAny)
	deleted, err := st.MessageDeletedFromSourceContext(ctx, initial.SourceID, chat.Msgs[3].ID)
	require.NoError(t, err)
	assert.True(t, deleted)
	observed := status.SeenObservedAt
	_, err = imp.Import(ctx, opts)
	require.NoError(t, err)
	rows, err = st.MessageMetadataBatch(ctx, initial.SourceID, []string{chat.Msgs[3].ID})
	require.NoError(t, err)
	assert.Equal(t, observed, store.ParseBeeperStatus(rows[chat.Msgs[3].ID].Metadata.String).SeenObservedAt)
}

// Serial: changes scan timing.
func TestBeeperReceiptBudgetPreservesReopenedHistory(t *testing.T) {
	oldInterval := tailScanInterval
	t.Cleanup(func() { tailScanInterval = oldInterval })
	f := newFakeBeeper(t)
	f.pageSize = 2
	now := time.Now().UTC().Truncate(time.Second)
	quiet := budgetTestChat("!quiet:example.test", 4, now.Add(-60*24*time.Hour))
	outgoingReceipt(&quiet.Msgs[3])
	f.addChat(quiet)
	f.addChat(budgetTestChat("!active:example.test", 1, now.Add(-time.Hour)))
	imp, st, done := newTestImporter(t, f)
	imp.client.limiter.SetLimit(rate.Inf)
	t.Cleanup(done)
	ctx := t.Context()
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	initial, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	older := quiet.Msgs[0]
	older.ID, older.SortKey, older.Timestamp = "older", -1, older.Timestamp.Add(-time.Hour)
	f.prependMsgs(quiet.ID, older)
	tailScanInterval = 0
	// Two requests leave room for discovery and forward sync, then
	// forward sync and backfill on retry. Polling first consumes both.
	opts.ShouldStop = func() bool {
		n := 0
		for _, req := range f.requests() {
			if strings.HasPrefix(req, "/v1/chats/"+quiet.ID+"/messages") && !strings.Contains(req, "/messages/") {
				n++
			}
		}
		return n >= 2
	}
	for visit := range 2 {
		f.resetRequests()
		sum, err := imp.Import(ctx, opts)
		require.NoError(t, err)
		require.True(t, sum.Stopped)
		if visit == 0 {
			assert.EqualValues(t, 1, sum.ChatsReopened)
			assert.False(t, latestBeeperState(t, imp).Chats[quiet.ID].Done)
		}
	}
	archived, err := st.MessageExistsBatchContext(ctx, initial.SourceID, []string{older.ID})
	require.NoError(t, err)
	assert.Contains(t, archived, older.ID)
}

// Serial: changes scan timing.
func TestBeeperReceiptBudgetResumesDailyRotation(t *testing.T) {
	f := newFakeBeeper(t)
	f.pageSize, f.chatPageSize = 2, 10
	imp, st := newHandlerTestImporter(t, f)
	imp.client.limiter.SetLimit(rate.Inf)
	synctest.Test(t, func(t *testing.T) {
		t.Cleanup(func() { require.NoError(t, st.Close()) })
		ctx := t.Context()
		now := time.Now().UTC()
		first := budgetTestChat("!quiet1:example.test", 8, now.Add(-60*24*time.Hour))
		next := budgetTestChat("!quiet2:example.test", 8, now.Add(-61*24*time.Hour))
		for _, m := range []*fakeMsg{&first.Msgs[7], &first.Msgs[5], &first.Msgs[3], &next.Msgs[7], &next.Msgs[5], &next.Msgs[3]} {
			outgoingReceipt(m)
		}
		f.addChat(first)
		f.addChat(next)
		f.addChat(budgetTestChat("!active:example.test", 1, now.Add(-time.Hour)))
		opts := ImportOptions{AccountID: "signal", NoMedia: true}
		initial, err := imp.Import(ctx, opts)
		require.NoError(t, err)

		// Each tick has room for the quiet chat's tail and head, but no third page.
		quietPages := func() int {
			pages := 0
			for _, req := range f.requests() {
				path, _, _ := strings.Cut(req, "?")
				if strings.HasPrefix(path, "/v1/chats/!quiet") && strings.HasSuffix(path, "/messages") {
					pages++
				}
			}
			return pages
		}
		opts.ShouldStop = func() bool { return quietPages() >= 2 }
		for day, older := range []int{5, 3} {
			time.Sleep(25 * time.Hour)
			seen := day == 0
			first.Msgs[7].Seen, next.Msgs[7].Seen = seen, seen
			first.Msgs[older].Seen = true
			next.Msgs[older].Seen = true
			total := 0
			laterStopped := false
			for tick := range 6 {
				f.resetRequests()
				sum, err := imp.Import(ctx, opts)
				require.NoError(t, err)
				total += quietPages()
				state := latestBeeperState(t, imp)
				if sum.Stopped && state.Chats[next.ID].ReceiptHead == state.TailScanStarted && state.TailScanStarted != "" {
					laterStopped = true
				}
				if tick == 0 {
					require.True(t, sum.Stopped)
				}
				if !sum.Stopped {
					break
				}
			}
			assert.True(t, laterStopped, "later chat must resume its older page on a subsequent tick")
			assert.Equal(t, 6, total, "two tails, two latest pages and two rotating pages")
			head, old, later, laterOld := first.Msgs[7].ID, first.Msgs[older].ID, next.Msgs[7].ID, next.Msgs[older].ID
			rows, err := st.MessageMetadataBatch(ctx, initial.SourceID, []string{head, old, later, laterOld})
			require.NoError(t, err)
			for id, want := range map[string]bool{head: seen, old: true, later: seen, laterOld: true} {
				status := store.ParseBeeperStatus(rows[id].Metadata.String)
				require.NotNil(t, status)
				assert.Equal(t, new(want), status.SeenByAny, "day %d, message %s", day+1, id)
			}
			require.Empty(t, latestBeeperState(t, imp).TailScanStarted)
		}
	})
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptRejectedCursorKeepsRoute(t *testing.T) {
	for _, tc := range []struct {
		name    string
		code    int
		missing bool
	}{
		{"bad request", http.StatusBadRequest, false},
		{"forbidden", http.StatusForbidden, false},
		{"not found", http.StatusNotFound, false},
		{"chat removed", http.StatusNotFound, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldInterval := tailScanInterval
			tailScanInterval = 0
			t.Cleanup(func() { tailScanInterval = oldInterval })
			ctx := t.Context()
			f := newFakeBeeper(t)
			f.pageSize = 2
			chat := budgetTestChat("!cursor:example.test", 10, time.Now().UTC().Add(-48*time.Hour))
			outgoingReceipt(&chat.Msgs[9])
			f.addChat(chat)
			f.addChat(budgetTestChat("!discovery:example.test", 1, time.Now().UTC().Add(-time.Hour)))
			imp, st := newHandlerTestImporter(t, f)
			imp.client.limiter.SetLimit(rate.Inf)
			opts := ImportOptions{AccountID: "signal", NoMedia: true}
			initial, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			var convID int64
			err = st.DB().QueryRowContext(ctx, st.Rebind(`SELECT id FROM conversations WHERE source_id = ? AND source_conversation_id = ?`), initial.SourceID, chat.ID).Scan(&convID)
			require.NoError(t, err)
			_, err = imp.Import(ctx, opts)
			require.NoError(t, err)
			saved := latestBeeperState(t, imp).Chats[chat.ID].ReceiptCursor
			require.NotEmpty(t, saved)
			provider := f.handler()
			imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/chats/"+chat.ID+"/messages" && r.URL.Query().Get("cursor") == saved {
					http.Error(w, "expired cursor", tc.code)
					return
				}
				provider(w, r)
			})
			sum, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			assert.Zero(t, sum.FetchErrors)
			state := latestBeeperState(t, imp)
			if tc.code == http.StatusNotFound {
				assert.Empty(t, state.Chats[chat.ID].ReceiptCursor)
				assert.Empty(t, state.Chats[chat.ID].ReceiptHead)
				require.NotEmpty(t, state.TailScanStarted)
			} else {
				assert.Equal(t, saved, state.Chats[chat.ID].ReceiptCursor)
				assert.Empty(t, state.TailScanStarted)
			}
			routeMetadata, err := st.GetConversationMetadataContext(ctx, convID)
			require.NoError(t, err)
			var metadata struct {
				Route store.MessagingRouteEvidence `json:"messaging_route"`
			}
			require.NoError(t, json.Unmarshal([]byte(routeMetadata.String), &metadata))
			assert.True(t, metadata.Route.MembershipComplete)
			if tc.missing {
				imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/v1/chats/"+chat.ID+"/messages" {
						http.NotFound(w, r)
						return
					}
					provider(w, r)
				})
				sum, err = imp.Import(ctx, opts)
				require.Error(t, err)
				assert.Positive(t, sum.FetchErrors)
				routeMetadata, err = st.GetConversationMetadataContext(ctx, convID)
				require.NoError(t, err)
				metadata.Route = store.MessagingRouteEvidence{}
				require.NoError(t, json.Unmarshal([]byte(routeMetadata.String), &metadata))
				assert.False(t, metadata.Route.MembershipComplete)
			} else {
				imp.client.http.Transport = handlerTransport(provider)
				_, err = imp.Import(ctx, opts)
				require.NoError(t, err)
				assert.Empty(t, latestBeeperState(t, imp).TailScanStarted)
			}
		})
	}
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptLimitDoesNotSeedState(t *testing.T) {
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.pageSize = 2
	chat := budgetTestChat("!limited:example.test", 8, time.Now().UTC().Add(-48*time.Hour))
	for i := range chat.Msgs {
		outgoingReceipt(&chat.Msgs[i])
	}
	f.addChat(chat)
	f.addChat(budgetTestChat("!discovery:example.test", 1, time.Now().UTC().Add(-time.Hour)))
	imp, _, done := newTestImporter(t, f)
	imp.client.limiter.SetLimit(rate.Inf)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	_, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	opts.Limit = 1
	_, err = imp.Import(ctx, opts)
	require.NoError(t, err)
	state := latestBeeperState(t, imp)
	assert.Empty(t, state.Chats[chat.ID].ReceiptHead)
	assert.Empty(t, state.Chats[chat.ID].ReceiptCursor)
	assert.Empty(t, state.TailScanStarted)
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptTransientAndUnauthorizedKeepCursor(t *testing.T) {
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusUnauthorized} {
		t.Run(http.StatusText(code), func(t *testing.T) {
			ctx := t.Context()
			f := newFakeBeeper(t)
			f.pageSize = 2
			chat := budgetTestChat("!failure:example.test", 10, time.Now().UTC().Add(-48*time.Hour))
			outgoingReceipt(&chat.Msgs[9])
			f.addChat(chat)
			f.addChat(budgetTestChat("!discovery:example.test", 1, time.Now().UTC().Add(-time.Hour)))
			imp, _ := newHandlerTestImporter(t, f)
			imp.client.limiter.SetLimit(rate.Inf)
			opts := ImportOptions{AccountID: "signal", NoMedia: true}
			_, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			_, err = imp.Import(ctx, opts)
			require.NoError(t, err)
			saved := latestBeeperState(t, imp).Chats[chat.ID].ReceiptCursor
			require.NotEmpty(t, saved)
			provider := f.handler()
			imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/chats/"+chat.ID+"/messages" && r.URL.Query().Get("cursor") == saved {
					w.Header().Set("Retry-After", "0")
					http.Error(w, "synthetic failure", code)
					return
				}
				provider(w, r)
			})
			sum, err := imp.Import(ctx, opts)
			if code == http.StatusUnauthorized {
				require.Error(t, err)
				assert.Positive(t, sum.FetchErrors)
			} else {
				require.NoError(t, err)
				assert.Zero(t, sum.FetchErrors)
				assert.Zero(t, sum.Errors)
				assert.Empty(t, latestBeeperState(t, imp).TailScanStarted)
			}
			assert.Equal(t, saved, latestBeeperState(t, imp).Chats[chat.ID].ReceiptCursor)
		})
	}
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptPersistentFailureDoesNotHoldDailyScan(t *testing.T) {
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		f := newFakeBeeper(t)
		f.pageSize = 2
		quiet := budgetTestChat("!persistent:example.test", 10, time.Now().UTC().Add(-48*time.Hour))
		outgoingReceipt(&quiet.Msgs[9])
		active := budgetTestChat("!discovery:example.test", 1, time.Now().UTC().Add(-time.Hour))
		f.addChat(quiet)
		f.addChat(active)
		imp, st := newHandlerTestImporter(t, f)
		t.Cleanup(func() { require.NoError(t, st.Close()) })
		imp.client.limiter.SetLimit(rate.Inf)
		opts := ImportOptions{AccountID: "signal", NoMedia: true}
		_, err := imp.Import(ctx, opts)
		require.NoError(t, err)
		// The next scan needs a distinct cycle ID under the frozen synctest clock.
		time.Sleep(time.Second)
		_, err = imp.Import(ctx, opts)
		require.NoError(t, err)
		saved := latestBeeperState(t, imp).Chats[quiet.ID].ReceiptCursor
		require.NotEmpty(t, saved)
		provider := f.handler()
		failures := 0
		imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/chats/"+quiet.ID+"/messages" && r.URL.Query().Get("cursor") == saved {
				failures++
				w.Header().Set("Retry-After", "0")
				http.Error(w, "synthetic failure", http.StatusServiceUnavailable)
				return
			}
			provider(w, r)
		})
		for cycle := range 2 {
			before := latestBeeperState(t, imp)
			previousFailures := failures
			time.Sleep(25 * time.Hour)
			f.appendMsg(active.ID, fakeMsg{ID: fmt.Sprintf("fresh-%d", cycle), SortKey: cycle + 1, Timestamp: time.Now().UTC(), Text: "new", SenderID: "@signal_ann:beeper.local"})
			sum, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			assert.Zero(t, sum.FetchErrors)
			assert.Zero(t, sum.Errors)
			state := latestBeeperState(t, imp)
			assert.Empty(t, state.TailScanStarted)
			assert.Greater(t, state.LastTailScan, before.LastTailScan)
			assert.Greater(t, state.ListWatermark, before.ListWatermark)
			assert.Equal(t, saved, state.Chats[quiet.ID].ReceiptCursor)
			assert.Greater(t, failures, previousFailures)
			var skipped int
			require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM sync_run_items WHERE status = 'skipped' AND error_kind = 'beeper_receipt_cursor_unavailable'`).Scan(&skipped))
			assert.Equal(t, cycle+1, skipped)
		}
	})
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptIncompleteProbeSkipsHead(t *testing.T) {
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	for _, fail := range []bool{false, true} {
		name := "uncertain boundary"
		if fail {
			name = "page error"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			f := newFakeBeeper(t)
			f.pageSize = 1
			chat := budgetTestChat("!incomplete:example.test", 30, time.Now().UTC().Add(-60*24*time.Hour))
			outgoingReceipt(&chat.Msgs[29])
			f.addChat(chat)
			f.addChat(budgetTestChat("!active:example.test", 1, time.Now().UTC().Add(-time.Hour)))
			imp, st, done := newTestImporter(t, f)
			imp.client.limiter.SetLimit(rate.Inf)
			t.Cleanup(done)
			opts := ImportOptions{AccountID: "signal", NoMedia: true}
			initial, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			run, err := st.GetLastSuccessfulSync(initial.SourceID)
			require.NoError(t, err)
			state, err := LoadSyncState(run.CursorAfter.String)
			require.NoError(t, err)
			state.Chats[chat.ID].Oldest = "29"
			state.Chats[chat.ID].OldestUncertain = true
			blob, err := state.Marshal()
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE sync_runs SET cursor_after = ? WHERE id = ?`), blob, run.ID)
			require.NoError(t, err)
			if fail {
				f.failMessageListCursor[chat.ID] = "28"
			}
			f.resetRequests()
			sum, err := imp.Import(ctx, opts)
			if fail {
				require.Error(t, err)
				assert.Positive(t, sum.FetchErrors)
			} else {
				require.NoError(t, err)
			}
			state = latestBeeperState(t, imp)
			assert.NotEmpty(t, state.TailScanStarted)
			assert.Empty(t, state.Chats[chat.ID].ReceiptHead)
			assert.Empty(t, state.Chats[chat.ID].ReceiptCursor)
			var headReads int
			for _, req := range f.requests() {
				path, query, _ := strings.Cut(req, "?")
				if path == "/v1/chats/"+chat.ID+"/messages" && !strings.Contains(query, "cursor=") {
					headReads++
				}
			}
			assert.Zero(t, headReads, "incomplete quiet probe must not read the receipt head")
		})
	}
}

// Serial: changes tailScanInterval.
func TestBeeperReceiptSinglePageTailCountdown(t *testing.T) {
	oldInterval := tailScanInterval
	tailScanInterval = 0
	t.Cleanup(func() { tailScanInterval = oldInterval })
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.pageSize = 2
	chat := budgetTestChat("!single:example.test", 2, time.Now().UTC().Add(-60*24*time.Hour))
	chat.TailCountdown = true
	outgoingReceipt(&chat.Msgs[1])
	f.addChat(chat)
	f.addChat(budgetTestChat("!active:example.test", 1, time.Now().UTC().Add(-time.Hour)))
	imp, _, done := newTestImporter(t, f)
	imp.client.limiter.SetLimit(rate.Inf)
	t.Cleanup(done)
	opts := ImportOptions{AccountID: "signal", NoMedia: true}
	_, err := imp.Import(ctx, opts)
	require.NoError(t, err)
	for range 2 {
		f.resetRequests()
		_, err = imp.Import(ctx, opts)
		require.NoError(t, err)
		assert.Empty(t, latestBeeperState(t, imp).Chats[chat.ID].ReceiptCursor)
		var pages []string
		for _, req := range f.requests() {
			path, _, _ := strings.Cut(req, "?")
			if path == "/v1/chats/"+chat.ID+"/messages" {
				pages = append(pages, req)
			}
		}
		require.Len(t, pages, 2, "one probe and one head, with no rotating page")
		assert.Contains(t, pages[0], "cursor=0&direction=before")
		assert.NotContains(t, pages[1], "cursor=")
	}
}
