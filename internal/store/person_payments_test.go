package store_test

import (
	"database/sql"
	"encoding/json"
	"strings"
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
	before, err := st.LoadPersonVCardSnapshotContext(ctx, person.ID)
	require.NoError(t, err)
	first, err := st.WritePersonPayment(ctx, person.ID, 0, &input)
	require.NoError(t, err)
	require.ErrorIs(t, st.DeletePersonContext(ctx, person.ID, person.Revision), store.ErrPersonRevisionConflict)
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
	assert.Equal(t, "unverified", list[0].EvidenceStatus)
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
	current, err := st.GetPersonContext(ctx, person.ID)
	require.NoError(t, err)
	_, err = st.WritePersonPayment(ctx, person.ID, second, nil)
	require.NoError(t, err)
	require.ErrorIs(t, st.DeletePersonContext(ctx, person.ID, current.Revision), store.ErrPersonRevisionConflict)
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
	assert.Equal(t, before.ProjectionRevision, card.ProjectionRevision)
	assert.Equal(t, before.Fingerprint, card.Fingerprint)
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
	require.NoError(t, st.DeletePersonContext(ctx, person.ID, profile.Person.Revision))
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
	b, err = st.GetPersonContext(ctx, b.ID)
	require.NoError(t, err)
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
	require.NotEqual(t, err1 == nil, err2 == nil, "expected one committed replacement: %v, %v", err1, err2)
	require.ErrorIs(t, st.DeletePersonContext(ctx, a.ID, merged.Person.Revision), store.ErrPersonRevisionConflict)
	a, err = st.GetPersonContext(ctx, a.ID)
	require.NoError(t, err)
	list, err := st.ListPersonPayments(ctx, a.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.Equal(t, &list[0].ID, list[1].SupersededBy)
	assert.Equal(t, first, list[1].ID)
	_, err = st.WritePersonPayment(ctx, a.ID, first, &input)
	require.ErrorIs(t, err, store.ErrPaymentConflict)
	split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
		SourcePersonID: a.ID, MergeID: merged.Merge.ID, ParticipantIDs: b.ParticipantIDs,
		ExpectedSourceRevision: a.Revision, IdempotencyKey: "payment-split", Actor: "test"})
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

func TestPersonPaymentRankAfterParticipantConsolidation(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	oldID := f.EnsureParticipant("alias@example.com", "Alex", "example.com")
	newID := f.EnsureParticipant("alex@example.com", "Alex", "example.com")
	person, _, err := f.Store.CreatePersonFromParticipant(oldID)
	require.NoError(t, err)
	for i, from := range []string{"alias@example.com", "forwarder@example.com"} {
		msg := f.PersistEmail(storetest.EmailSpec{From: from, SentAt: time.Unix(int64(1000+i), 0)})
		_, err = f.Store.WritePersonPayment(ctx, person.ID, 0, &store.PersonPaymentInput{
			MessageID: msg, Instructions: store.PaymentInstructions{Method: "zelle", Handle: from}})
		require.NoError(t, err)
	}
	require.NoError(t, f.Store.MergeParticipantsContext(ctx, oldID, newID))
	list, err := f.Store.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	require.Len(t, list, 2)
	assert.True(t, list[0].SenderBound)
	assert.Equal(t, &newID, list[0].SenderID)
	assert.Equal(t, "available", list[0].EvidenceStatus)
	assert.Equal(t, "alias@example.com", list[0].Sender)
	assert.False(t, list[1].SenderBound)
}

func TestPersonPaymentEvidenceAfterAttachmentRefreshAndReuse(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	st := f.Store
	person, _, err := st.CreatePersonFromParticipant(f.EnsureParticipant("alex@example.com", "Alex", "example.com"))
	require.NoError(t, err)
	msg := f.PersistEmail(storetest.EmailSpec{From: "alex@example.com", SentAt: time.Unix(1000, 0)})
	write := store.AttachmentWrite{Filename: "invoice.pdf", SourcePartKey: "mime:1", Role: store.AttachmentRoleStandalone}
	save := func(hash string) int64 {
		t.Helper()
		write.ContentHash = hash
		write.StoragePath = hash[:2] + "/" + hash
		require.NoError(t, st.UpsertAttachmentRecord(ctx, msg, write))
		var id int64
		require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT id FROM attachments WHERE message_id = ?"), msg).Scan(&id))
		return id
	}
	original := strings.Repeat("ab", 32)
	attachment := save(original)
	input := store.PersonPaymentInput{MessageID: msg, AttachmentID: &attachment,
		Instructions: store.PaymentInstructions{Method: "wise", Handle: "example"}}
	_, err = st.WritePersonPayment(ctx, person.ID, 0, &input)
	require.NoError(t, err)
	check := func(status string) {
		t.Helper()
		list, err := st.ListPersonPayments(ctx, person.ID)
		require.NoError(t, err)
		require.Len(t, list, 1)
		assert.Equal(t, status, list[0].EvidenceStatus)
		assert.Equal(t, &original, list[0].AttachmentHash)
		assert.Equal(t, &write.SourcePartKey, list[0].SourcePartKey)
		assert.Equal(t, &attachment, list[0].AttachmentID)
	}
	check("available")
	require.Equal(t, attachment, save(strings.Repeat("cd", 32)))
	check("changed")
	_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM attachments WHERE id = ?"), attachment)
	require.NoError(t, err)
	replacement := save(original)
	if !st.IsPostgreSQL() {
		require.Equal(t, attachment, replacement)
	}
	check("unavailable")
}

func TestPersonPaymentEvidenceAfterPurgeAndReimport(t *testing.T) {
	f := storetest.New(t)
	st := f.Store
	if st.IsPostgreSQL() {
		t.Skip("Message purge and automatic ID reuse are SQLite-only")
	}
	ctx := t.Context()
	person, _, err := st.CreatePersonFromParticipant(f.EnsureParticipant("alex@example.com", "Alex", "example.com"))
	require.NoError(t, err)
	const providerID = "beeper-user-42"
	sender, err := st.EnsureParticipantByIdentifierContext(ctx, "beeper", providerID, "")
	require.NoError(t, err)
	message := f.NewMessage().WithSentAt(time.Unix(1000, 0)).Build()
	message.SenderID = sql.NullInt64{Int64: sender, Valid: true}
	msg, err := st.UpsertMessageContext(ctx, message)
	require.NoError(t, err)
	_, err = st.WritePersonPayment(ctx, person.ID, 0, &store.PersonPaymentInput{
		MessageID: msg, Instructions: store.PaymentInstructions{Method: "wise", Handle: "example"}})
	require.NoError(t, err)
	before, err := st.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	require.Len(t, before, 1)
	require.NotNil(t, before[0].SourceMessageID)
	require.Equal(t, "available", before[0].EvidenceStatus)
	filter := store.PurgeFilter{MessageIDs: []int64{msg}}
	plan, err := st.PlanPurgeContext(ctx, filter)
	require.NoError(t, err)
	deleted, err := st.ExecutePurgeContext(ctx, filter, plan.Total, plan.Digest)
	require.NoError(t, err)
	require.Equal(t, int64(1), deleted)
	require.Equal(t, msg, f.PersistEmail(storetest.EmailSpec{From: "alex@example.com", SentAt: time.Unix(1000, 0)}))
	after, err := st.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	require.Len(t, after, 1)
	assert.Equal(t, "unavailable", after[0].EvidenceStatus)
	assert.Equal(t, providerID, after[0].Sender)
	assert.Equal(t, before[0].SourceMessageID, after[0].SourceMessageID)
	assert.Equal(t, storetest.OwnerAddress, after[0].SourceIdentifier)
}

func TestPersonPaymentReimportAttribution(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	const providerID = "beeper-user-42"
	sender, err := f.Store.EnsureParticipantByIdentifierContext(ctx, "beeper", providerID, "")
	require.NoError(t, err)
	person, _, err := f.Store.CreatePersonFromParticipant(sender)
	require.NoError(t, err)
	other := f.EnsureParticipant("other@example.com", "Other", "example.com")
	sent := time.Date(2026, 4, 12, 12, 30, 0, 123000000, time.FixedZone("offset", -7*3600))
	upsert := func(id int64, at time.Time) int64 {
		t.Helper()
		message := f.NewMessage().WithSourceMessageID("same-message").WithSentAt(at).Build()
		message.SenderID = sql.NullInt64{Int64: id, Valid: true}
		msgID, err := f.Store.UpsertMessageContext(ctx, message)
		require.NoError(t, err)
		return msgID
	}
	msg := upsert(sender, sent)
	_, err = f.Store.WritePersonPayment(ctx, person.ID, 0, &store.PersonPaymentInput{
		MessageID: msg, Instructions: store.PaymentInstructions{Method: "wise", Handle: "example"}})
	require.NoError(t, err)
	for _, tc := range []struct {
		sender int64
		sent   time.Time
		status string
	}{
		{sender, sent.UTC(), "available"},
		{other, sent, "changed"},
		{sender, sent.Add(time.Second), "changed"},
		{sender, sent, "available"},
	} {
		require.Equal(t, msg, upsert(tc.sender, tc.sent))
		versions, err := f.Store.ListPersonPayments(ctx, person.ID)
		require.NoError(t, err)
		require.Len(t, versions, 1)
		assert.Equal(t, tc.status, versions[0].EvidenceStatus)
		assert.Equal(t, providerID, versions[0].Sender)
		assert.Equal(t, &sender, versions[0].SenderID)
		assert.True(t, sent.Equal(versions[0].SentAt))
	}
}

func TestPersonPaymentRejectsUnencodableUTCYear(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	sender := f.EnsureParticipant("alex@example.com", "Alex", "example.com")
	person, _, err := f.Store.CreatePersonFromParticipant(sender)
	require.NoError(t, err)
	msg := f.PersistEmail(storetest.EmailSpec{From: "alex@example.com", SentAt: time.Unix(1000, 0)})
	input := store.PersonPaymentInput{MessageID: msg, Instructions: store.PaymentInstructions{Method: "wise", Handle: "original"}}
	id, err := f.Store.WritePersonPayment(ctx, person.ID, 0, &input)
	require.NoError(t, err)
	boundary, err := time.Parse(time.RFC3339, "9999-12-31T23:59:59-01:00")
	require.NoError(t, err)
	input.Instructions.Handle = "replacement"
	input.ValidFrom = &boundary
	_, err = f.Store.WritePersonPayment(ctx, person.ID, id, &input)
	require.ErrorIs(t, err, store.ErrPaymentInput)
	invalidSource := f.NewMessage().WithSentAt(boundary).Build()
	invalidSource.SenderID = sql.NullInt64{Int64: sender, Valid: true}
	input.MessageID, err = f.Store.UpsertMessageContext(ctx, invalidSource)
	require.NoError(t, err)
	input.ValidFrom = new(time.Unix(1000, 0))
	_, err = f.Store.WritePersonPayment(ctx, person.ID, id, &input)
	require.ErrorIs(t, err, store.ErrPaymentInput)
	versions, err := f.Store.ListPersonPayments(ctx, person.ID)
	require.NoError(t, err)
	require.Len(t, versions, 1)
	assert.Equal(t, id, versions[0].ID)
	assert.Nil(t, versions[0].RetiredAt)
	assert.Equal(t, "original", versions[0].Instructions.Handle)
	_, err = json.Marshal(versions)
	require.NoError(t, err)
}

func TestPersonPaymentSuccessorLookup(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	// A delete checks for predecessors once per removed version. Keep the
	// chain small relative to unrelated owners so a scan is expensive.
	_, err := st.DB().ExecContext(ctx, `WITH RECURSIVE n(i) AS (
		SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2000
	) INSERT INTO person_payment_versions (
		person_uid, instructions, message_id, source_type, source_identifier, sender, sent_at, valid_from
	) SELECT CASE WHEN i <= 3 THEN 'chain' ELSE 'other-' || i END,
		'{}', i, 'email', 'test', 'alex@example.com', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP FROM n`)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, `UPDATE person_payment_versions
		SET superseded_by = id + 1, retired_at = CURRENT_TIMESTAMP WHERE message_id IN (1, 2)`)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, "ANALYZE person_payment_versions")
	require.NoError(t, err)
	const lookup = "SELECT 1 FROM person_payment_versions WHERE superseded_by = 3"
	const index = "idx_person_payment_versions_superseded_by"
	if st.IsPostgreSQL() {
		assert.Contains(t, strings.Join(queryStrings(t, st, "EXPLAIN "+lookup+" FOR KEY SHARE"), "\n"), index)
	} else {
		var id, parent, unused int
		var detail string
		require.NoError(t, st.DB().QueryRowContext(ctx, "EXPLAIN QUERY PLAN "+lookup).Scan(&id, &parent, &unused, &detail))
		assert.Contains(t, detail, index)
	}
	result, err := st.DB().ExecContext(ctx, "DELETE FROM person_payment_versions WHERE person_uid = 'chain'")
	require.NoError(t, err)
	deleted, err := result.RowsAffected()
	require.NoError(t, err)
	assert.Equal(t, int64(3), deleted)
}
