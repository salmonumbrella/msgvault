package store

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newBeeperSendPGFixture(t *testing.T) (*Store, BeeperSend, Message) {
	t.Helper()
	skipUnlessPostgresInternal(t)
	st := newPGStoreInternal(t)
	src, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(src.ID, "chat", "direct_chat", "chat")
	require.NoError(t, err)
	op := BeeperSend{SourceID: src.ID, AccountID: src.Identifier, OperationID: "one", RequestHash: "req", PayloadHash: "payload"}
	msg := Message{ConversationID: conv, SourceID: src.ID, SourceMessageID: "old", MessageType: "beeper", IsFromMe: true}
	return st, op, msg
}

func TestBeeperSendPostgresDeleteClearsPin(t *testing.T) {
	st, op, msg := newBeeperSendPGFixture(t)
	ctx := t.Context()
	require.NoError(t, st.RecordBeeperSendContext(ctx, op, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"old"}`))
	id, err := st.UpsertMessage(&msg)
	require.NoError(t, err)
	got, err := st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Equal(t, id, got)

	// Public purge is SQLite-only. Exercise the PostgreSQL foreign key directly.
	_, err = st.DB().ExecContext(ctx, "DELETE FROM messages WHERE id = $1", id)
	require.NoError(t, err)
	reused, err := st.UpsertMessage(&msg)
	require.NoError(t, err)
	require.NotEqual(t, id, reused)
	got, err = st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Zero(t, got)
}

func TestBeeperSendRecordDuringReanchor(t *testing.T) {
	st, op, msg := newBeeperSendPGFixture(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	id, err := st.UpsertMessage(&msg)
	require.NoError(t, err)

	// Stop reanchor at the first message update, after its receipt sweep.
	blocker, err := st.DB().BeginTx(ctx, nil)
	require.NoError(t, err)
	defer func() { _ = blocker.Rollback() }()
	var pid int
	require.NoError(t, blocker.QueryRowContext(ctx, "SELECT pg_backend_pid() FROM messages WHERE id = $1 FOR UPDATE", id).Scan(&pid))
	reanchored := make(chan error, 1)
	go func() {
		_, err := st.ApplyBeeperReanchor(ctx, op.SourceID, BeeperReanchorApply{
			SyncStateJSON: `{}`, Rekeys: []BeeperMessageRekey{{MessageID: id, NewSourceMessageID: "pending"}},
		})
		reanchored <- err
	}()
	reanchorPID := waitForPGBlockedQuery(ctx, t, st, pid, "%UPDATE messages%")

	recorded := make(chan error, 1)
	go func() {
		recorded <- st.RecordBeeperSendContext(ctx, op, "accepted", `{"status":"accepted","chat_id":"chat","pending_message_id":"pending"}`)
	}()
	// Let an unprotected insert commit, or observe it waiting for reanchor.
	require.Eventually(t, func() bool {
		var blocked bool
		return len(recorded) != 0 || st.DB().QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity WHERE $1 = ANY(pg_blocking_pids(pid)))`, reanchorPID).Scan(&blocked) == nil && blocked
	}, 10*time.Second, 10*time.Millisecond)
	require.NoError(t, blocker.Commit())
	require.NoError(t, waitForSourceOperation(t, reanchored))
	require.NoError(t, waitForSourceOperation(t, recorded))
	got, err := st.ArchivedBeeperSendContext(ctx, op)
	require.NoError(t, err)
	require.Zero(t, got, "reassigned ID belongs to the old message")
}
