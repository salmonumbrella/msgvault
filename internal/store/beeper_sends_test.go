package store_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperSendInterruptedClaimSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.db")
	st := testutil.NewSQLiteTestStoreAt(t, path)
	src, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	op := store.BeeperSend{SourceID: src.ID, AccountID: src.Identifier, OperationID: "lost", RequestHash: "req", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(t.Context(), op, "remote_unknown", `{"status":"remote_unknown"}`))
	require.NoError(t, st.Close())
	reopened, err := store.OpenForTest(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	got, err := reopened.BeeperSendOutcomeContext(t.Context(), op)
	require.NoError(t, err)
	require.JSONEq(t, `{"status":"remote_unknown"}`, got)
	lost := op
	op.OperationID = "other"
	require.ErrorIs(t, reopened.RecordBeeperSendContext(t.Context(), op, "remote_unknown", `{"status":"remote_unknown"}`), store.ErrBeeperSendConflict)
	require.NoError(t, reopened.FinishBeeperSendContext(t.Context(), lost, "confirmed_not_sent", `{"status":"confirmed_not_sent"}`))
	require.NoError(t, reopened.RecordBeeperSendContext(t.Context(), op, "remote_unknown", `{"status":"remote_unknown"}`))
}

func TestBeeperSendReanchorPinsOnlyProvenIDs(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	src, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(src.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	message := func(id string) int64 {
		m, err := st.UpsertMessage(&store.Message{ConversationID: conv, SourceID: src.ID, SourceMessageID: id, MessageType: "beeper", IsFromMe: true})
		require.NoError(t, err)
		return m
	}
	op := store.BeeperSend{OperationID: "one", SourceID: src.ID, AccountID: src.Identifier, RequestHash: "request", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"pending"}`))
	first := message("pending")
	second := message("other")
	third := message("third")
	unlinked := op
	unlinked.OperationID = "two"
	require.NoError(t, st.RecordBeeperSendContext(ctx, unlinked, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"unseen"}`))
	beforeReplay := op
	beforeReplay.OperationID = "three"
	require.NoError(t, st.RecordBeeperSendContext(ctx, beforeReplay, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"synced"}`))
	synced := message("synced")
	check := func(send store.BeeperSend, want int64) {
		got, err := st.ArchivedBeeperSendContext(ctx, send)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	check(op, first)
	check(unlinked, 0)
	_, err = st.ApplyBeeperReanchor(ctx, src.ID, store.BeeperReanchorApply{SyncStateJSON: `{}`, Rekeys: []store.BeeperMessageRekey{
		{MessageID: synced, NewSourceMessageID: "new-synced"},
		{MessageID: first, NewSourceMessageID: "rekeyed"}, {MessageID: second, NewSourceMessageID: "pending"}, {MessageID: third, NewSourceMessageID: "unseen"},
	}})
	require.NoError(t, err)
	check(op, first)
	check(unlinked, 0)
	check(beforeReplay, synced)
}

func TestBeeperSendSourceLifecycle(t *testing.T) {
	for _, mode := range []string{"serialized", "maintenance"} {
		t.Run(mode, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			ctx := t.Context()
			into, err := st.GetOrCreateSource("beeper", "personal")
			require.NoError(t, err)
			from, err := st.GetOrCreateSource("beeper", "work")
			require.NoError(t, err)
			op := store.BeeperSend{OperationID: "lost\t\"key", SourceID: from.ID, AccountID: from.Identifier, RequestHash: "req", PayloadHash: "payload"}
			require.NoError(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", `{"status":"remote_unknown"}`))
			merge := store.MergeSourcesRequest{FromSourceID: from.ID, IntoSourceID: into.ID}
			_, err = st.MergeSourcesContext(ctx, merge)
			require.ErrorIs(t, err, store.ErrSourceMergeInvalid)
			remove := func() error {
				if mode == "serialized" {
					_, _, err := st.RemoveSourceSerialized(ctx, from.ID)
					return err
				}
				return st.RemoveSource(from.ID)
			}
			err = remove()
			require.ErrorIs(t, err, store.ErrBeeperSendConflict)
			require.ErrorContains(t, err, `"lost\t\"key"`)
			require.NotContains(t, err.Error(), op.OperationID)
			saved, err := st.BeeperSendOutcomeContext(ctx, op)
			require.NoError(t, err)
			require.JSONEq(t, `{"status":"remote_unknown"}`, saved)
			require.NoError(t, st.FinishBeeperSendContext(ctx, op, "confirmed_not_sent", `{"status":"confirmed_not_sent"}`))
			merge.DryRun = true
			_, err = st.MergeSourcesContext(ctx, merge)
			require.NoError(t, err)

			require.NoError(t, remove())
			var remaining int
			require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT COUNT(*) FROM beeper_sends WHERE source_id = ?"), from.ID).Scan(&remaining))
			require.Zero(t, remaining)
			recreated, err := st.GetOrCreateSource("beeper", from.Identifier)
			require.NoError(t, err)
			op.SourceID = recreated.ID
			outcome, err := st.BeeperSendOutcomeContext(ctx, op)
			require.NoError(t, err)
			require.Empty(t, outcome)
			require.NoError(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", `{"status":"remote_unknown"}`))
		})
	}
}

func TestBeeperSendPurgePreventsRowReuse(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	ctx := t.Context()
	src, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(src.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	msg := store.Message{ConversationID: conv, SourceID: src.ID, SourceMessageID: "42", MessageType: "beeper", IsFromMe: true}
	op := store.BeeperSend{OperationID: "one", SourceID: src.ID, AccountID: src.Identifier, RequestHash: "req", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"42"}`))
	unseen := op
	unseen.OperationID = "unseen"
	require.NoError(t, st.RecordBeeperSendContext(ctx, unseen, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"42"}`))
	id, err := st.UpsertMessage(&msg)
	require.NoError(t, err)
	pinned, err := st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Equal(t, id, pinned)
	filter := store.PurgeFilter{MessageIDs: []int64{id}}
	plan, err := st.PlanPurgeContext(ctx, filter)
	require.NoError(t, err)
	deleted, err := st.ExecutePurgeContext(ctx, filter, plan.Total, plan.Digest)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	// Reuse both the internal row ID and the provider ID.
	reused, err := st.UpsertMessage(&msg)
	require.NoError(t, err)
	require.Equal(t, id, reused)
	pinned, err = st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Zero(t, pinned)
	pinned, err = st.ArchivedBeeperSendContext(ctx, unseen)
	require.NoError(t, err)
	require.Zero(t, pinned)
}

func TestBeeperSendMergePinsBeforeTransfer(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	from, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	into, err := st.GetOrCreateSource("beeper", "personal")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(from.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	op := store.BeeperSend{OperationID: "merged", SourceID: from.ID, AccountID: from.Identifier, RequestHash: "req", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"pending"}`))
	id, err := st.UpsertMessage(&store.Message{ConversationID: conv, SourceID: from.ID, SourceMessageID: "pending", MessageType: "beeper", IsFromMe: true})
	require.NoError(t, err)
	other := op
	other.SourceID, other.AccountID = into.ID, into.Identifier
	require.NoError(t, st.RecordBeeperSendContext(ctx, other, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"pending"}`))
	otherConv, err := st.EnsureConversationWithType(into.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	otherID, err := st.UpsertMessage(&store.Message{ConversationID: otherConv, SourceID: into.ID, SourceMessageID: "pending", MessageType: "beeper", IsFromMe: true})
	require.NoError(t, err)
	// No replay between sync and merge to pin the receipt on demand.
	_, err = st.MergeSourcesContext(ctx, store.MergeSourcesRequest{FromSourceID: from.ID, IntoSourceID: into.ID})
	require.NoError(t, err)
	got, err := st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Equal(t, id, got)
	got, err = st.ArchivedBeeperSendContext(ctx, other)
	require.NoError(t, err)
	require.Equal(t, otherID, got)
}

func TestBeeperSendRecovery(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	work, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	home, err := st.GetOrCreateSource("beeper", "home")
	require.NoError(t, err)
	op := store.BeeperSend{SourceID: work.ID, AccountID: work.Identifier, OperationID: "op", RequestHash: "req", PayloadHash: "payload"}
	const claim = `{"status":"remote_unknown","chat_id":"chat","pending_message_id":"42"}`
	const resolved = `{"status":"confirmed_sent","chat_id":"chat","pending_message_id":"42"}`
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", claim))
	for _, wrong := range []store.BeeperSend{
		{SourceID: home.ID, AccountID: work.Identifier, OperationID: "op", RequestHash: "req", PayloadHash: "payload"},
		{SourceID: work.ID, AccountID: home.Identifier, OperationID: "op", RequestHash: "req", PayloadHash: "payload"},
	} {
		got, err := st.BeeperSendOutcomeContext(ctx, wrong)
		require.NoError(t, err)
		require.Empty(t, got)
		got, err = st.InspectBeeperSendContext(ctx, &wrong)
		require.NoError(t, err)
		require.Empty(t, got)
		got, err = st.UnresolvedBeeperSendContext(ctx, wrong)
		require.NoError(t, err)
		require.Empty(t, got)
		require.ErrorIs(t, st.FinishBeeperSendContext(ctx, wrong, "confirmed_sent", resolved), store.ErrBeeperSendConflict)
		wrong.OperationID = "new"
		require.Error(t, st.RecordBeeperSendContext(ctx, wrong, "remote_unknown", claim))
	}
	other := op
	other.SourceID, other.AccountID = home.ID, home.Identifier
	require.NoError(t, st.RecordBeeperSendContext(ctx, other, "remote_unknown", claim))
	mismatch := op
	mismatch.RequestHash = "unrelated"
	_, err = st.BeeperSendOutcomeContext(ctx, mismatch)
	require.ErrorIs(t, err, store.ErrBeeperSendConflict)
	require.ErrorIs(t, st.FinishBeeperSendContext(ctx, mismatch, "confirmed_sent", resolved), store.ErrBeeperSendConflict)
	conv, err := st.EnsureConversationWithType(work.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	messageID, err := st.UpsertMessage(&store.Message{ConversationID: conv, SourceID: work.ID, SourceMessageID: "42", MessageType: "beeper", IsFromMe: true})
	require.NoError(t, err)
	recoverOp := store.BeeperSend{SourceID: work.ID, AccountID: work.Identifier, OperationID: "op"}
	got, err := st.InspectBeeperSendContext(ctx, &recoverOp)
	require.NoError(t, err)
	require.JSONEq(t, claim, got)
	require.Equal(t, op, recoverOp)
	var unpinned bool
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT archived_message_id IS NULL AND lookup_allowed FROM beeper_sends WHERE account_id = 'work'").Scan(&unpinned))
	require.True(t, unpinned)
	require.Error(t, st.FinishBeeperSendContext(ctx, op, "confirmed_sent", `{"status":"confirmed_sent","chat_id":"chat","pending_message_id":"99"}`))
	require.NoError(t, st.FinishBeeperSendContext(ctx, recoverOp, "confirmed_sent", resolved))
	require.ErrorIs(t, st.FinishBeeperSendContext(ctx, op, "confirmed_not_sent", `{"status":"confirmed_not_sent"}`), store.ErrBeeperSendConflict)
	got, err = st.BeeperSendOutcomeContext(ctx, op)
	require.NoError(t, err)
	require.JSONEq(t, resolved, got)
	pinned, err := st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Equal(t, messageID, pinned)
	got, err = st.UnresolvedBeeperSendContext(ctx, other)
	require.NoError(t, err)
	require.Equal(t, other.OperationID, got)
}

func TestBeeperSendValidateReceipt(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	src, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	op := store.BeeperSend{SourceID: src.ID, AccountID: src.Identifier, OperationID: "op", RequestHash: "req", PayloadHash: "payload"}
	for name, raw := range map[string]string{
		"empty":              "",
		"malformed":          "{",
		"null":               "null",
		"missing status":     "{}",
		"wrong status":       `{"status":"refused"}`,
		"numeric pending ID": `{"status":"accepted","chat_id":"chat","pending_message_id":42}`,
		"missing chat":       `{"status":"accepted","pending_message_id":"42"}`,
		"wrong operation":    `{"status":"accepted","chat_id":"chat","pending_message_id":"42","operation_id":"other"}`,
		"missing pending ID": `{"status":"accepted","chat_id":"chat"}`,
		"blank pending ID":   `{"status":"accepted","chat_id":"chat","pending_message_id":" "}`,
		"future format":      `{"status":"accepted","chat_id":"chat","pending_message_id":"42","version":2}`,
	} {
		t.Run(name, func(t *testing.T) {
			send := op
			send.OperationID = name
			send.PayloadHash = name
			require.ErrorIs(t, st.RecordBeeperSendContext(ctx, send, "accepted", raw), store.ErrInvalidBeeperSend)
			send.OperationID += "-finish"
			const claim = `{"status":"remote_unknown"}`
			require.NoError(t, st.RecordBeeperSendContext(ctx, send, "remote_unknown", claim))
			require.ErrorIs(t, st.FinishBeeperSendContext(ctx, send, "accepted", raw), store.ErrInvalidBeeperSend)
			got, err := st.BeeperSendOutcomeContext(ctx, send)
			require.NoError(t, err)
			require.JSONEq(t, claim, got)
		})
	}
	conv, err := st.EnsureConversationWithType(src.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	_, err = st.UpsertMessage(&store.Message{ConversationID: conv, SourceID: src.ID, SourceMessageID: "42", MessageType: "beeper", IsFromMe: true})
	require.NoError(t, err)
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"42"}`))
	id, err := st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Zero(t, id)

	_, err = st.DB().ExecContext(ctx, `UPDATE beeper_sends SET outcome =
		'{"status":"accepted","chat_id":"chat","pending_message_id":"42","version":2}' WHERE operation_id = 'op'`)
	require.NoError(t, err)
	got, err := st.BeeperSendOutcomeContext(ctx, op)
	require.ErrorIs(t, err, store.ErrInvalidBeeperSend)
	require.Empty(t, got)
}
