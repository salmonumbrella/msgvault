//go:build cgo

package store

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBeeperReceiptPageBatchesMetadata(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, observer := newSQLObservedStore(t)
	source, err := st.GetOrCreateSourceContext(ctx, "beeper", "synthetic-account")
	require.NoError(t, err)
	chat, err := st.EnsureConversationWithTypeContext(ctx, source.ID, "chat", "direct_chat", "")
	require.NoError(t, err)
	ids := []string{"m1", "m2"}
	metadata := sql.NullString{String: `{"provider":"beeper"}`, Valid: true}
	for _, id := range ids {
		messageID, err := st.UpsertMessageContext(ctx, &Message{
			SourceID: source.ID, ConversationID: chat, SourceMessageID: id,
			MessageType: "beeper", IsFromMe: true,
		})
		require.NoError(t, err)
		require.NoError(t, st.SetMessageMetadataContext(ctx, messageID, metadata))
	}

	observer.Reset()
	page, err := st.StoredMessagesContext(ctx, source.ID, BeeperRawFormat, ids)
	require.NoError(t, err)
	require.Len(t, observer.Statements(), 1)
	require.Len(t, page, len(ids))
	for _, id := range ids {
		require.Equal(t, "beeper", page[id].MessageType)
		require.Equal(t, sql.NullBool{Bool: true, Valid: true}, page[id].SourceIsFromMe)
		require.Equal(t, metadata, page[id].Metadata)
	}

	report := BeeperStatus{SeenByAny: new(true)}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	refresh := func(at time.Time, wantChange bool) {
		t.Helper()
		observer.Reset()
		batch, err := st.MessageMetadataBatch(ctx, source.ID, ids)
		require.NoError(t, err)
		require.Len(t, observer.Statements(), 1)
		require.Len(t, batch, len(ids))

		observer.Reset()
		for _, id := range ids {
			row := batch[id]
			require.Equal(t, page[id].ID, row.ID)
			if wantChange {
				require.Equal(t, metadata, row.Metadata)
			} else {
				require.Equal(t, &BeeperStatus{SeenByAny: new(true), SeenObservedAt: &now}, ParseBeeperStatus(row.Metadata.String))
			}
			updated, write, err := MergeBeeperStatus(row.Metadata.String, report, at)
			require.NoError(t, err)
			require.Equal(t, wantChange, write)
			if write {
				require.NoError(t, st.SetMessageMetadataContext(ctx, row.ID, sql.NullString{String: updated, Valid: true}))
			}
		}
		if !wantChange {
			assert.Empty(t, observer.Statements(), "unchanged replay should need only the preload")
			return
		}
		for _, query := range observer.Statements() {
			sqlText := strings.ToLower(strings.TrimSpace(query))
			if strings.HasPrefix(sqlText, "select") {
				assert.NotContains(t, sqlText, "metadata", "receipt refresh reread metadata after preload")
			}
		}
	}
	refresh(now, true)
	refresh(now.Add(time.Hour), false)
}
