package store_test

import (
	"database/sql"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperReceiptWriteGuards(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	report := store.BeeperStatus{SeenByAny: new(true)}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, sourceType, messageType string
		outgoing                      bool
	}{
		{"incoming", "beeper", "beeper", false},
		{"other message", "beeper", "email", true},
		{"other source", "gmail", "beeper", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, err := st.GetOrCreateSourceContext(ctx, tc.sourceType, "synthetic-account")
			require.NoError(t, err)
			chat, err := st.EnsureConversationWithTypeContext(ctx, source.ID, "chat", "direct_chat", "")
			require.NoError(t, err)
			id, err := st.UpsertMessageContext(ctx, &store.Message{
				SourceID: source.ID, ConversationID: chat, SourceMessageID: tc.name,
				MessageType: tc.messageType, IsFromMe: tc.outgoing,
			})
			require.NoError(t, err)
			row := store.MessageMetadataRecord{ID: id}
			changed, err := st.MergeBeeperStatusContext(ctx, &row, report, now)
			if tc.outgoing {
				require.ErrorContains(t, err, "ineligible")
			} else {
				require.NoError(t, err)
			}
			assert.False(t, changed)
			got, err := st.GetMessageMetadataContext(ctx, id)
			require.NoError(t, err)
			assert.False(t, got.Valid)
		})
	}
}

func TestBeeperReceiptPreservesConcurrentMetadataAndDeletion(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSourceContext(ctx, "beeper", "synthetic-account")
	require.NoError(t, err)
	chat, err := st.EnsureConversationWithTypeContext(ctx, source.ID, "chat", "direct_chat", "")
	require.NoError(t, err)
	id, err := st.UpsertMessageContext(ctx, &store.Message{
		SourceID: source.ID, ConversationID: chat, SourceMessageID: "m1",
		MessageType: "beeper", IsFromMe: true,
	})
	require.NoError(t, err)
	batch, err := st.MessageMetadataBatch(ctx, source.ID, []string{"m1"})
	require.NoError(t, err)
	row := batch["m1"]
	require.Equal(t, id, row.ID)
	edit := sql.NullString{String: `{"keep":true}`, Valid: true}
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, edit))
	report := store.BeeperStatus{SeenByAny: new(true)}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	changed, err := st.MergeBeeperStatusContext(ctx, &row, report, now)
	require.ErrorContains(t, err, "stale metadata")
	assert.False(t, changed)
	assert.False(t, row.Metadata.Valid)
	row.Metadata, err = st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	require.JSONEq(t, edit.String, row.Metadata.String)
	require.NoError(t, st.MarkMessageDeletedContext(ctx, source.ID, "m1"))
	changed, err = st.MergeBeeperStatusContext(ctx, &row, report, now)
	require.NoError(t, err)
	assert.True(t, changed)
	deleted, err := st.MessageDeletedFromSourceContext(ctx, source.ID, "m1")
	require.NoError(t, err)
	assert.True(t, deleted)
	got, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.JSONEq(t, `{"keep":true,"beeper_status":{"seen_by_any":true,"seen_observed_at":"2026-01-01T00:00:00Z"}}`, got.String)
}

func TestHasOutgoingBeeperMessages(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSourceContext(ctx, "beeper", "one@example.test")
	require.NoError(t, err)
	other, err := st.GetOrCreateSourceContext(ctx, "beeper", "two@example.test")
	require.NoError(t, err)
	chat, err := st.EnsureConversation(ctx, source.ID, "chat", "Chat")
	require.NoError(t, err)
	_, err = st.UpsertMessageContext(ctx, &store.Message{SourceID: source.ID, ConversationID: chat, SourceMessageID: "incoming", MessageType: "beeper"})
	require.NoError(t, err)
	got, err := st.HasOutgoingBeeperMessages(ctx, source.ID, chat)
	require.NoError(t, err)
	assert.False(t, got)
	_, err = st.UpsertMessageContext(ctx, &store.Message{SourceID: source.ID, ConversationID: chat, SourceMessageID: "outgoing", MessageType: "beeper", IsFromMe: true})
	require.NoError(t, err)
	got, err = st.HasOutgoingBeeperMessages(ctx, source.ID, chat)
	require.NoError(t, err)
	assert.True(t, got)
	got, err = st.HasOutgoingBeeperMessages(ctx, other.ID, chat)
	require.NoError(t, err)
	assert.False(t, got)
}
