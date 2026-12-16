package store

import (
	"database/sql"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFirstSeenCoverageUsesSenderIndex(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	src, err := st.GetOrCreateSourceContext(ctx, "gmail", "owner@example.test")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(ctx, src.ID, "thread", "Thread")
	require.NoError(t, err)
	actor, err := st.EnsureParticipantByIdentifierContext(ctx, "email", "actor@example.test", "Actor")
	require.NoError(t, err)
	_, err = st.UpsertMessageContext(ctx, &Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: "message", MessageType: "email", SenderID: sql.NullInt64{Int64: actor, Valid: true}})
	require.NoError(t, err)
	plan := explainPlan(t, st, `SELECT id FROM messages WHERE sender_id = ? AND id > ? AND id <= ? ORDER BY id LIMIT ?`, actor, 0, 100, 10)
	// SQLite indexes include the rowid; PostgreSQL needs the explicit (sender_id, id) index.
	assert.Contains(t, plan, "idx_messages_sender")
	query, args := st.firstSeenCoverageQuery(1)
	assert.Contains(t, explainPlan(t, st, query, args...), "idx_activity_recipient_participant_message")
}

func TestParticipantActivityExpansionBoundedRestart(t *testing.T) {
	ctx := t.Context()
	st := openTestStore(t)
	src, err := st.GetOrCreateSourceContext(ctx, "gmail", "owner@example.test")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(ctx, src.ID, "thread", "Thread")
	require.NoError(t, err)
	actor, err := st.EnsureParticipantByIdentifierContext(ctx, "email", "actor@example.test", "Actor")
	require.NoError(t, err)
	var ids []int64
	for i := range 5 {
		sender := sql.NullInt64{Int64: actor, Valid: i < 3}
		id, err := st.UpsertMessageContext(ctx, &Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: fmt.Sprintf("message-%d", i), MessageType: "email", SenderID: sender})
		require.NoError(t, err)
		if i >= 3 {
			_, err = st.DB().ExecContext(ctx, `INSERT INTO message_recipients (message_id, participant_id, recipient_type) VALUES (?, ?, 'to')`, id, actor)
			require.NoError(t, err)
		}
		ids = append(ids, id)
	}
	control, err := st.UpsertMessageContext(ctx, &Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: "unrelated", MessageType: "email"})
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, `DELETE FROM activity_projection_queue`)
	require.NoError(t, err)
	_, _, err = st.CreatePersonFromParticipantContext(ctx, actor)
	require.NoError(t, err)
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM activity_projection_queue`).Scan(&count))
	assert.Zero(t, count)
	expanded, err := st.expandActivityParticipantQueueContext(ctx, func() error { return nil }, 2)
	require.NoError(t, err)
	require.True(t, expanded)
	var cursor int64
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT after_message_id FROM activity_projection_participant_queue`).Scan(&cursor))
	assert.Equal(t, ids[1], cursor)
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM activity_projection_queue`).Scan(&count))
	assert.Equal(t, 2, count)
	// A fresh call resumes from the committed cursor.
	for range 5 {
		expanded, err = st.expandActivityParticipantQueueContext(ctx, func() error { return nil }, 2)
		require.NoError(t, err)
		if !expanded {
			break
		}
	}
	assert.False(t, expanded, "participant queue should drain within the bound")
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM activity_projection_queue`).Scan(&count))
	assert.Equal(t, 5, count)
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM activity_projection_queue WHERE message_id = ?`, control).Scan(&count))
	assert.Zero(t, count)
}
