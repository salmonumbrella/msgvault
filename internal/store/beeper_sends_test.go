package store_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperSendUpgrade(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	for _, id := range []string{"fresh", "upgrade"} {
		if id == "upgrade" {
			_, err := st.DB().ExecContext(ctx, "DROP TABLE beeper_sends")
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, "UPDATE archive_metadata SET value = '71' WHERE key = 'schema_version'")
			require.NoError(t, err)
			require.NoError(t, st.InitSchemaUnlessCurrentContext(ctx))
		}
		op := store.BeeperSend{OperationID: id, RequestHash: "request", PayloadHash: "payload"}
		require.NoError(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", "claim"))
		op.OperationID += "2"
		require.ErrorIs(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", "claim"), store.ErrBeeperSendConflict)
	}
}

func TestBeeperSendInterruptedClaimSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.db")
	st := testutil.NewSQLiteTestStoreAt(t, path)
	op := store.BeeperSend{OperationID: "lost", RequestHash: "req", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(t.Context(), op, "remote_unknown", "claim"))
	require.NoError(t, st.Close())
	reopened, err := store.OpenForTest(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	got, err := reopened.BeeperSendOutcomeContext(t.Context(), op)
	require.NoError(t, err)
	require.Equal(t, "claim", got)
	lost := op
	op.OperationID = "other"
	require.ErrorIs(t, reopened.RecordBeeperSendContext(t.Context(), op, "remote_unknown", "claim"), store.ErrBeeperSendConflict)
	require.NoError(t, reopened.FinishBeeperSendContext(t.Context(), lost, "confirmed_not_sent", "owner checked"))
	require.NoError(t, reopened.RecordBeeperSendContext(t.Context(), op, "remote_unknown", "new claim"))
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
	first := message("pending")
	second := message("other")
	third := message("third")
	op := store.BeeperSend{OperationID: "one", SourceID: src.ID, AccountID: src.Identifier, RequestHash: "request", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "accepted", `{"chat_id":"chat","pending_message_id":"pending"}`))
	unlinked := op
	unlinked.OperationID = "two"
	require.NoError(t, st.RecordBeeperSendContext(ctx, unlinked, "accepted", `{"chat_id":"chat","pending_message_id":"unseen"}`))
	beforeReplay := op
	beforeReplay.OperationID = "three"
	require.NoError(t, st.RecordBeeperSendContext(ctx, beforeReplay, "accepted", `{"chat_id":"chat","pending_message_id":"synced"}`))
	synced := message("synced")
	check := func(send store.BeeperSend, pending string, want int64) {
		got, err := st.ArchivedBeeperSendContext(ctx, send, "chat", pending)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	check(op, "pending", first)
	check(unlinked, "unseen", 0)
	_, err = st.ApplyBeeperReanchor(ctx, src.ID, store.BeeperReanchorApply{SyncStateJSON: `{}`, Rekeys: []store.BeeperMessageRekey{
		{MessageID: synced, NewSourceMessageID: "new-synced"},
		{MessageID: first, NewSourceMessageID: "rekeyed"}, {MessageID: second, NewSourceMessageID: "pending"}, {MessageID: third, NewSourceMessageID: "unseen"},
	}})
	require.NoError(t, err)
	check(op, "pending", first)
	check(unlinked, "unseen", 0)
	check(beforeReplay, "synced", synced)
}
