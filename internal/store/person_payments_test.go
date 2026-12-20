package store_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonPaymentHistory(t *testing.T) {
	f := storetest.New(t)
	st := f.Store
	ctx := t.Context()
	person, _, err := st.CreatePersonFromParticipant(f.EnsureParticipant("alex@example.com", "Alex", "example.com"))
	require.NoError(t, err)
	sent := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	source := f.PersistEmail(storetest.EmailSpec{From: "alex@example.com", SentAt: sent, FileName: "details.txt"})
	other := f.PersistEmail(storetest.EmailSpec{From: "other@example.com", SentAt: sent.Add(time.Hour)})
	var attachment int64
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT id FROM attachments WHERE message_id = ?"), source).Scan(&attachment))
	empty, err := st.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	assert.NotNil(t, empty)
	assert.Empty(t, empty)
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT version_count FROM person_payment_reads WHERE person_uid = ?"), person.VCardUID).Scan(&count))
	assert.Zero(t, count)

	input := store.PersonPaymentInput{MessageID: other, AttachmentID: &attachment, Instructions: store.PaymentInstructions{Method: "venmo", Handle: "@private-sentinel"}}
	_, err = st.WritePersonPayment(ctx, person.ID, 0, &input)
	require.ErrorIs(t, err, store.ErrPaymentInput)
	input.MessageID = source
	first, err := st.WritePersonPayment(ctx, person.ID, 0, &input)
	require.NoError(t, err)
	input.MessageID = other
	input.AttachmentID = nil
	input.Instructions.Handle = "@second"
	second, err := st.WritePersonPayment(ctx, person.ID, 0, &input)
	require.NoError(t, err)
	list, err := st.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, first, list[0].ID)
	assert.True(t, list[0].SenderBound)
	assert.Equal(t, &attachment, list[0].AttachmentID)
	assert.Equal(t, second, list[1].ID)
	assert.False(t, list[1].SenderBound)
	assert.True(t, sent.Equal(list[0].ValidFrom))

	wire := store.PaymentInstructions{Method: "wire", Wire: &store.PaymentWire{Account: "00123", Routing: "0001", IBAN: "EX001", Currency: "USD", SWIFTBIC: "EXAMPLE", BankName: "Example", BankAddress: "One Street", Beneficiary: "Alex", Institution: "012", Transit: "004", IntermediaryBank: "Other", Reference: "test"}, Note: "private"}
	input.Instructions = wire
	_, err = st.WritePersonPayment(ctx, person.ID, first, &input)
	require.ErrorIs(t, err, store.ErrPaymentConflict)
	input.ValidFrom = new(sent.Add(time.Hour * 2))
	wireID, err := st.WritePersonPayment(ctx, person.ID, 0, &input)
	require.NoError(t, err)
	_, err = st.WritePersonPayment(ctx, person.ID, second, nil)
	require.NoError(t, err)
	_, err = st.WritePersonPayment(ctx, person.ID, second, nil)
	require.ErrorIs(t, err, store.ErrPaymentConflict)
	_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM messages WHERE id = ?"), source)
	require.NoError(t, err)
	list, err = st.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	require.Len(t, list, 3)
	assert.Equal(t, "alex@example.com", list[0].Sender)
	assert.True(t, sent.Equal(list[0].SentAt))
	assert.Equal(t, wireID, list[1].ID)
	assert.Equal(t, wire, list[1].Instructions)
	assert.True(t, input.ValidFrom.Equal(list[1].ValidFrom))
	assert.NotNil(t, list[2].RetiredAt)
	assert.Nil(t, list[2].SupersededBy)

	profile, err := st.GetPersonProfileContext(ctx, person.ID)
	require.NoError(t, err)
	card, err := st.LoadPersonVCardSnapshotContext(ctx, person.ID)
	require.NoError(t, err)
	document, err := st.LoadPersonSemanticDocumentContext(ctx, person.ID)
	require.NoError(t, err)
	raw, err := json.Marshal([]any{profile, card, document})
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "private-sentinel")
	_, err = st.DB().ExecContext(ctx, "DROP TABLE person_payment_reads")
	require.NoError(t, err)
	list, err = st.ListPersonPayments(ctx, person.ID)
	require.Error(t, err)
	assert.Nil(t, list)
	require.NoError(t, st.DeletePersonContext(ctx, person.ID, person.Revision))
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM person_payment_versions").Scan(&count))
	assert.Zero(t, count)
}

func TestPersonPaymentMergeAndReplacement(t *testing.T) {
	f := storetest.New(t)
	st := f.Store
	ctx := t.Context()
	a, _, err := st.CreatePersonFromParticipant(f.EnsureParticipant("a@example.com", "A", "example.com"))
	require.NoError(t, err)
	b, _, err := st.CreatePersonFromParticipant(f.EnsureParticipant("b@example.com", "B", "example.com"))
	require.NoError(t, err)
	source := f.PersistEmail(storetest.EmailSpec{From: "b@example.com", SentAt: time.Unix(1000, 0)})
	input := store.PersonPaymentInput{MessageID: source, Instructions: store.PaymentInstructions{Method: "other", Handle: "private-sentinel"}}
	first, err := st.WritePersonPayment(ctx, b.ID, 0, &input)
	require.NoError(t, err)
	_, err = st.WritePersonPayment(ctx, a.ID, first, &input)
	require.ErrorIs(t, err, store.ErrPaymentConflict)
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: a.ID, AbsorbedID: b.ID, ExpectedSurvivorRevision: a.Revision, ExpectedAbsorbedRevision: b.Revision, IdempotencyKey: "payment-merge", Actor: "test"})
	require.NoError(t, err)
	input.Instructions.Handle = "replacement"
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := st.WritePersonPayment(ctx, a.ID, first, &input)
			results <- err
		}()
	}
	err1, err2 := <-results, <-results
	require.True(t, (err1 == nil) != (err2 == nil), "expected one committed replacement: %v, %v", err1, err2)
	list, err := st.ListPersonPayments(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, &list[0].ID, list[1].SupersededBy)
	assert.Equal(t, first, list[1].ID)
	_, err = st.WritePersonPayment(ctx, a.ID, first, &input)
	require.ErrorIs(t, err, store.ErrPaymentConflict)
	split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
		SourcePersonID: a.ID, MergeID: merged.Merge.ID, ParticipantIDs: b.ParticipantIDs,
		ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "payment-split", Actor: "test"})
	require.NoError(t, err)
	require.True(t, split.ExactReversal)
	restored, err := st.ListPersonPayments(ctx, split.NewPerson.ID)
	require.NoError(t, err)
	assert.Equal(t, list, restored)
	remaining, err := st.ListPersonPayments(ctx, a.ID)
	require.NoError(t, err)
	assert.Empty(t, remaining)
	require.NoError(t, st.DeletePersonContext(ctx, split.NewPerson.ID, split.NewPerson.Revision))
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM person_payment_versions").Scan(&count))
	assert.Zero(t, count)
}

func TestPersonPaymentProtectsCardDAVDeletionButAllowsRefresh(t *testing.T) {
	st, account, book := newCardDAVResourceStore(t)
	ctx := t.Context()
	syncBook := func(upserts ...store.CardDAVRemoteResource) {
		t.Helper()
		books, err := st.ListCardDAVAddressBooksContext(ctx, store.AllCardDAVAccounts)
		require.NoError(t, err)
		_, err = st.ApplyCardDAVSyncPlanContext(ctx, store.CardDAVSyncPlan{AddressBookID: book.ID,
			ConnectionGeneration: account.ConnectionGeneration, SyncRevision: books[0].SyncRevision, ReplaceAll: true, Upserts: upserts})
		require.NoError(t, err)
	}
	input := remoteResource(book.CanonicalURL+"alice.vcf", "remote-alice", "Alice", "alice@example.test", `"one"`)
	syncBook(input)
	resource, err := st.GetCardDAVResourceContext(ctx, book.ID, input.Href)
	require.NoError(t, err)
	require.NotNil(t, resource.PersonID)
	id := *resource.PersonID
	source, err := st.GetOrCreateSource("gmail", storetest.OwnerAddress)
	require.NoError(t, err)
	f := &storetest.Fixture{T: t, Store: st, Source: source}
	msg := f.PersistEmail(storetest.EmailSpec{From: "other@example.com", SentAt: time.Unix(1000, 0)})
	_, err = st.WritePersonPayment(ctx, id, 0, &store.PersonPaymentInput{MessageID: msg,
		Instructions: store.PaymentInstructions{Method: "wise", Handle: "private-sentinel"}})
	require.NoError(t, err)
	changed := remoteResource(input.Href, "remote-alice", "Alice", "new@example.test", `"two"`)
	changed.SemanticHash = "changed"
	syncBook(changed)
	points, err := st.ListPersonContactPointsContext(ctx, id, true)
	require.NoError(t, err)
	assert.Equal(t, []string{"new@example.test"}, contactPointValues(points))
	syncBook()
	history, err := st.ListPersonPayments(ctx, id)
	require.NoError(t, err)
	require.Len(t, history, 1)
	assert.Equal(t, "private-sentinel", history[0].Instructions.Handle)
}
