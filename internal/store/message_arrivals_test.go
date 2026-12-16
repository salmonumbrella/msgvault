package store_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestMessageArrivalCommits(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	source, err := st.GetOrCreateSource("slack", "fixture")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(ctx, source.ID, "thread", "Thread")
	require.NoError(t, err)
	message := func(id string) *store.Message {
		return &store.Message{SourceID: source.ID, ConversationID: conv, MessageType: "slack", SourceMessageID: id}
	}
	head := func() int64 {
		pos, _, err := st.MessageArrivalHead(ctx)
		require.NoError(t, err)
		return pos
	}
	wake := st.ChangeFeedWake()
	first := message("first")
	id, err := st.UpsertMessageContext(ctx, first)
	require.NoError(t, err)
	require.NotEqual(t, wake, st.ChangeFeedWake())
	select {
	case <-wake:
	default:
		require.Fail(t, "no wake after commit")
	}
	wake = st.ChangeFeedWake()
	pos := head()
	require.Positive(t, pos)
	first.Subject = sql.NullString{String: "edited", Valid: true}
	_, err = st.UpsertMessageContext(ctx, first)
	require.NoError(t, err)
	rollback := errors.New("discard")
	err = st.WithSourceWriteTxContext(ctx, source.ID, func(ctx context.Context) error {
		if _, err := st.UpsertMessageContext(ctx, message("discard")); err != nil {
			return err
		}
		return rollback
	})
	require.ErrorIs(t, err, rollback)
	assert.Equal(t, pos, head())
	_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM messages WHERE id=?"), id)
	require.NoError(t, err)
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM message_arrivals").Scan(&count))
	assert.Zero(t, count)
	assert.Equal(t, pos, head())
	batch := []*store.MessagePersistData{{Message: message("batch1"), PreserveLabels: true}, {Message: message("batch2"), PreserveLabels: true}}
	if st.IsPostgreSQL() {
		require.True(t, st.CanBatchPersistMessages(batch))
	}
	err = st.WithSourceWriteTxContext(ctx, source.ID, func(ctx context.Context) error {
		_, err := st.PersistMessagesContext(ctx, batch)
		select {
		case <-wake:
			assert.Fail(t, "woke before outer commit")
		default:
		}
		return err
	})
	require.NoError(t, err)
	select {
	case <-wake:
	default:
		require.Fail(t, "no wake after batch commit")
	}
	wake = st.ChangeFeedWake()
	page, err := st.ListMessageArrivals(ctx, pos, head(), 0, false, 5)
	require.NoError(t, err)
	require.Len(t, page.Messages, 2)
	assert.Greater(t, page.Messages[0].ArrivalPos, pos)
	assert.Greater(t, page.Messages[1].ArrivalPos, page.Messages[0].ArrivalPos)
	_, err = st.PersistMessagesContext(ctx, batch)
	require.NoError(t, err)
	select {
	case <-wake:
		assert.Fail(t, "read or replay woke a waiter")
	default:
	}
}

func TestMessageArrivalPostgresCommitOrder(t *testing.T) {
	st := testutil.NewTestStore(t)
	if !st.IsPostgreSQL() {
		t.Skip("PostgreSQL transactions can commit out of xid order")
	}
	ctx := t.Context()
	src, err := st.GetOrCreateSource("slack", "fixture")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(ctx, src.ID, "thread", "Thread")
	require.NoError(t, err)
	// Insert in the older transaction first. Its deferred arrival must not
	// hold back, or later replay, the younger transaction's committed row.
	tx, err := st.DB().BeginTx(ctx, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	const insert = "INSERT INTO messages (source_id,conversation_id,source_message_id,message_type) VALUES ($1,$2,$3,'slack')"
	_, err = tx.ExecContext(ctx, insert, src.ID, conv, "older")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, insert, src.ID, conv, "younger")
	require.NoError(t, err)
	start, _, err := st.MessageArrivalHead(ctx)
	require.NoError(t, err)
	require.Positive(t, start)
	require.NoError(t, tx.Commit())
	end, _, err := st.MessageArrivalHead(ctx)
	require.NoError(t, err)
	page, err := st.ListMessageArrivals(ctx, start, end, 0, false, 2)
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	assert.Equal(t, "older", page.Messages[0].SourceMessageID)
	page, err = st.ListMessageArrivals(ctx, page.Messages[0].ArrivalPos, end, 0, false, 2)
	require.NoError(t, err)
	assert.Empty(t, page.Messages)
}

func TestMessageArrivalUpgrade(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	drop := "DROP TRIGGER trg_message_arrival"
	if st.IsPostgreSQL() {
		drop += " ON messages"
	}
	_, err := st.DB().ExecContext(ctx, drop)
	require.NoError(t, err)
	drop = "DROP TRIGGER trg_message_reply_arrival"
	if st.IsPostgreSQL() {
		drop += " ON messages"
	}
	_, err = st.DB().ExecContext(ctx, drop)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, "DROP TABLE message_arrivals")
	require.NoError(t, err)
	if st.IsPostgreSQL() {
		_, err = st.DB().ExecContext(ctx, "DROP TABLE message_arrival_clock")
		require.NoError(t, err)
	}
	src, _, err := testutil.CreateIndexedSourceMessage(ctx, st, "upgrade@example.test", "old", "history", "")
	require.NoError(t, err)
	require.NoError(t, st.InitSchemaContext(ctx))
	_, _, err = testutil.CreateIndexedSourceMessage(ctx, st, src.Identifier, "old", "new subject", "")
	require.NoError(t, err)
	_, id, err := testutil.CreateIndexedSourceMessage(ctx, st, src.Identifier, "backfill", "late import", "")
	require.NoError(t, err)
	head, _, err := st.MessageArrivalHead(ctx)
	require.NoError(t, err)
	page, err := st.ListMessageArrivals(ctx, 0, head, 0, false, 5)
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	assert.Equal(t, id, page.Messages[0].ID)
}

func TestMessageArrivalEmailLinkWake(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	parent := f.CreateMessage("email-parent")
	child := f.CreateMessage("email-child")
	require.NoError(t, st.RecordEmailHeadersContext(ctx, f.Source.ID, parent, "parent@example.test", ""))
	require.NoError(t, st.RecordEmailHeadersContext(ctx, f.Source.ID, child, "child@example.test", "parent@example.test"))
	before, _, err := st.MessageArrivalHead(ctx)
	require.NoError(t, err)
	wake := st.ChangeFeedWake()
	require.NoError(t, st.ResolveEmailReplyParentsContext(ctx, f.Source.ID, 0, nil))
	select {
	case <-wake:
	default:
		require.Fail(t, "email link did not wake waiters")
	}
	after, _, err := st.MessageArrivalHead(ctx)
	require.NoError(t, err)
	page, err := st.ListMessageArrivals(ctx, before, after, 0, true, 10)
	require.NoError(t, err)
	require.Len(t, page.Messages, 1)
	assert.Equal(t, child, page.Messages[0].ID)
}
