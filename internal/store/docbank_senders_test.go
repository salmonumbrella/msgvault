package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestDocbankSenderPage(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	st := f.Store
	mid := f.CreateMessage("shared")
	f.SeedDocumentAttachments(mid, []storetest.DocumentAttachment{{VersionID: "first"}, {VersionID: "second"}})
	phone, err := st.EnsurePhoneParticipantContext(ctx, "+15555550101", "Example")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE messages SET sender_id=? WHERE id=?"), phone, mid)
	require.NoError(t, err)
	st.SetDocbankAttachmentPageSizeForTest(1)
	high, err := st.BeeperMediaAttachmentHighWater(ctx)
	require.NoError(t, err)
	other, err := st.DocbankSenderPage(ctx, "other", 0, high)
	require.NoError(t, err)
	require.Len(t, other, 1)
	assert.Zero(t, other[0].NodeID)
	first, err := st.DocbankSenderPage(ctx, "attachments", 0, high)
	require.NoError(t, err)
	require.Len(t, first, 1)
	assert.Equal(t, "first", first[0].VersionID)
	assert.Equal(t, "phone", first[0].Kind)
	assert.Equal(t, "+15555550101", first[0].Value)
	second, err := st.DocbankSenderPage(ctx, "attachments", first[0].AttachmentID, high)
	require.NoError(t, err)
	require.Len(t, second, 1)
	assert.Equal(t, "second", second[0].VersionID)
	assert.Equal(t, high, second[0].AttachmentID)
}
