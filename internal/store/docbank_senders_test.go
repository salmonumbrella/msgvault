package store_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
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
	require.NotEmpty(t, first[0].MessageRef)
	assert.Equal(t, first[0].MessageRef, second[0].MessageRef)
	require.NoError(t, st.RecordDocbankSender(ctx, "attachments", first[0], "delivered"))
	if st.IsPostgreSQL() {
		_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM messages WHERE id=?"), mid)
		require.NoError(t, err)
	} else {
		filter := store.PurgeFilter{MessageIDs: []int64{mid}}
		plan, err := st.PlanPurgeContext(ctx, filter)
		require.NoError(t, err)
		_, err = st.ExecutePurgeContext(ctx, filter, plan.Total, plan.Digest)
		require.NoError(t, err)
	}
	replacement := f.CreateMessage("replacement")
	if !st.IsPostgreSQL() {
		require.Equal(t, mid, replacement)
	}
	_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE messages SET sender_id=? WHERE id=?"), phone, replacement)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO attachments(message_id,filename,content_hash,storage_path,attachment_state)
        VALUES (?,'file',?,?,'stored')`), replacement, first[0].BlobHash, first[0].BlobHash[:2]+"/"+first[0].BlobHash)
	require.NoError(t, err)
	high, err = st.BeeperMediaAttachmentHighWater(ctx)
	require.NoError(t, err)
	fresh, err := st.DocbankSenderPage(ctx, "attachments", 0, high)
	require.NoError(t, err)
	require.Len(t, fresh, 1)
	assert.Equal(t, first[0].VersionID, fresh[0].VersionID)
	assert.NotEmpty(t, fresh[0].MessageRef)
	assert.NotEqual(t, first[0].MessageRef, fresh[0].MessageRef)
	assert.False(t, fresh[0].Fingerprint.Valid)
}

func TestDocbankSenderEnvelope(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	st := f.Store
	mid := f.CreateMessage("legacy")
	f.SeedDocumentAttachments(mid, []storetest.DocumentAttachment{{VersionID: "version"}})
	alias, err := st.EnsureParticipantContext(ctx, "alias@example.org", "", "example.org")
	require.NoError(t, err)
	other, err := st.EnsureParticipantContext(ctx, "other@example.org", "", "example.org")
	require.NoError(t, err)
	add := func(id int64, role, address string) {
		t.Helper()
		_, err := st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO message_recipients
			(message_id, participant_id, recipient_type, email_address) VALUES (?,?,?,?)`), mid, id, role, address)
		require.NoError(t, err)
	}
	check := func(kind, value string) {
		t.Helper()
		page, err := st.DocbankSenderPage(ctx, "attachments", 0, 100)
		require.NoError(t, err)
		require.Len(t, page, 1)
		assert.Equal(t, kind, page[0].Kind)
		assert.Equal(t, value, page[0].Value)
	}
	add(other, "to", "other@example.org")
	check("withdrawn", "")
	add(alias, "from", "alias@example.org")
	check("email", "alias@example.org")
	_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE messages SET sender_id=? WHERE id=?"), alias, mid)
	require.NoError(t, err)
	require.NoError(t, st.MergeParticipantsContext(ctx, alias, other))
	check("email", "alias@example.org")
	_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE messages SET sender_id=NULL WHERE id=?"), mid)
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipantContext(ctx, other)
	require.NoError(t, err)
	check("vcard_uid", person.VCardUID)
	// A merge can leave several distinct From aliases on one participant.
	add(other, "from", "another-alias@example.org")
	check("withdrawn", "")
	third, err := st.EnsureParticipantContext(ctx, "third@example.org", "", "example.org")
	require.NoError(t, err)
	add(third, "from", "third@example.org")
	check("withdrawn", "")
}

func TestDocbankSenderRelay(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	st := f.Store
	mid := f.CreateMessage("relayed")
	f.SeedDocumentAttachments(mid, []storetest.DocumentAttachment{{VersionID: "version"}})
	author, err := st.EnsureParticipantByIdentifierContext(ctx, "github", "example_author", "Author")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE messages SET sender_id=? WHERE id=?"), author, mid)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO message_recipients
		(message_id, participant_id, recipient_type, email_address, is_relayed)
		VALUES (?, ?, 'from', 'relay@example.org', TRUE)`), mid, author)
	require.NoError(t, err)
	check := func(kind, value string) {
		t.Helper()
		page, err := st.DocbankSenderPage(ctx, "attachments", 0, 100)
		require.NoError(t, err)
		require.Len(t, page, 1)
		assert.Equal(t, kind, page[0].Kind)
		assert.Equal(t, value, page[0].Value)
	}
	check("handle", "github/example_author")
	person, _, err := st.CreatePersonFromParticipantContext(ctx, author)
	require.NoError(t, err)
	check("vcard_uid", person.VCardUID)
	require.NoError(t, st.DeletePersonContext(ctx, person.ID, person.Revision))
	check("handle", "github/example_author")
}
