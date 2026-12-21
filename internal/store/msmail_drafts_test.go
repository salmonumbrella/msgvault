package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestMSMailDraftOwnership(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	first, err := st.GetOrCreateSource("msmail", "first@example.test")
	require.NoError(t, err)
	second, err := st.GetOrCreateSource("msmail", "second@example.test")
	require.NoError(t, err)
	original := store.MSMailDraft{SourceID: first.ID, ProviderID: "immutable-id", ChangeKey: "v1", RawMIME: "Subject: test\r\n\r\noriginal"}
	id, err := st.PersistMSMailDraftContext(ctx, original)
	require.NoError(t, err)
	require.NotEmpty(t, id)
	duplicate := original
	duplicate.RawMIME = "replacement"
	_, err = st.PersistMSMailDraftContext(ctx, duplicate)
	require.Error(t, err)
	duplicate.SourceID = second.ID
	secondID, err := st.PersistMSMailDraftContext(ctx, duplicate)
	require.NoError(t, err)
	assert.NotEqual(t, id, secondID)
	_, err = st.GetMSMailDraftContext(ctx, original.ProviderID)
	require.ErrorIs(t, err, store.ErrMSMailDraftNotFound)
	_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM sources WHERE id = ?"), second.ID)
	require.NoError(t, err)
	_, err = st.GetMSMailDraftContext(ctx, secondID)
	require.ErrorIs(t, err, store.ErrMSMailDraftNotFound)
	got, err := st.GetMSMailDraftContext(ctx, id)
	require.NoError(t, err)
	original.DraftID = id
	assert.Equal(t, original, got)
}
