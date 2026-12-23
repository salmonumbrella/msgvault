package store_test

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

var (
	paymentSentAt = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	wirePayment   = store.PaymentInstructions{Method: "wire", Wire: &store.PaymentWire{
		Account: "SYNTH-ACCT-A", IBAN: "XX00-SYNTH", SwiftBIC: "SYNTH-BIC!",
	}}
)

func assertNoPaymentSentinel(t *testing.T, value any, label string) {
	t.Helper()
	raw, err := json.Marshal(value)
	require.NoError(t, err)
	for _, sentinel := range []string{"SYNTH-ACCT-A", "XX00-SYNTH", "SYNTH-BIC!"} {
		assert.NotContains(t, string(raw), sentinel, label)
	}
}

// seedPaymentMessage stores an email from sender@example.test.
func seedPaymentMessage(t *testing.T, st *store.Store) int64 {
	t.Helper()
	source, err := st.GetOrCreateSource("gmail", "owner@example.test")
	require.NoError(t, err)
	sender, err := st.EnsureParticipant("sender@example.test", "Synthetic Sender", "example.test")
	require.NoError(t, err)
	conversation, err := st.EnsureConversation(t.Context(), source.ID, "payment-thread", "Payment details")
	require.NoError(t, err)
	id, err := st.UpsertMessage(&store.Message{
		SourceID: source.ID, ConversationID: conversation, SourceMessageID: "payment-message", MessageType: "email",
		SenderID: sql.NullInt64{Int64: sender, Valid: true}, SentAt: sql.NullTime{Time: paymentSentAt, Valid: true},
	})
	require.NoError(t, err)
	return id
}

// seedPaymentRecord creates a person whose wire payment cites messageID.
func seedPaymentRecord(t *testing.T, st *store.Store, messageID int64) *store.Person {
	t.Helper()
	person, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Synthetic Payee"})
	require.NoError(t, err)
	_, err = st.WritePersonPaymentContext(t.Context(), person.ID, 0, &store.PersonPaymentInput{MessageID: messageID, Instructions: wirePayment})
	require.NoError(t, err)
	return person
}

func TestPersonPaymentLifecycle(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	messageID := seedPaymentMessage(t, st)
	person := seedPaymentRecord(t, st, messageID)

	versions, err := st.ListPersonPaymentsContext(ctx, person.ID)
	require.NoError(err)
	require.Len(versions, 1)
	first := versions[0]
	sent := paymentSentAt
	assert.Contains(first.Sender, "sender@example.test")
	assert.True(sent.Equal(first.SentAt))
	assert.True(sent.Equal(first.ValidFrom), "valid_from defaults to the message time")
	assert.Equal(&messageID, first.MessageID)
	assert.Equal(wirePayment, first.Instructions)
	assert.Nil(first.RetiredAt)

	later := sent.Add(24 * time.Hour)
	replacement := &store.PersonPaymentInput{MessageID: messageID, ValidFrom: &later, Instructions: store.PaymentInstructions{
		Method: "zelle", Handle: "payee@example.test",
	}}
	secondID, err := st.WritePersonPaymentContext(ctx, person.ID, first.ID, replacement)
	require.NoError(err)
	_, err = st.WritePersonPaymentContext(ctx, person.ID, first.ID, replacement)
	require.ErrorIs(err, store.ErrPaymentConflict, "a replaced version is no longer current")

	versions, err = st.ListPersonPaymentsContext(ctx, person.ID)
	require.NoError(err)
	require.Len(versions, 2)
	assert.Equal(secondID, versions[0].ID, "current versions come first")
	assert.Equal(first.ID, versions[1].ID)
	assert.Equal(&secondID, versions[1].SupersededBy)
	assert.NotNil(versions[1].RetiredAt)

	_, err = st.WritePersonPaymentContext(ctx, person.ID, secondID, nil)
	require.NoError(err)
	_, err = st.WritePersonPaymentContext(ctx, person.ID, secondID, nil)
	require.ErrorIs(err, store.ErrPaymentConflict)
	other, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Other"})
	require.NoError(err)
	_, err = st.WritePersonPaymentContext(ctx, other.ID, secondID, nil)
	require.ErrorIs(err, store.ErrPaymentConflict, "a version is addressed only through its person")

	var receipts, versionsRead int
	require.NoError(st.DB().QueryRowContext(ctx, st.Rebind(`SELECT COUNT(*), SUM(version_count) FROM person_payment_reads
		WHERE person_uid = ? AND read_at IS NOT NULL`), person.VCardUID).Scan(&receipts, &versionsRead))
	assert.Equal([]int{2, 3}, []int{receipts, versionsRead}, "one owner receipt per list, with the version counts 1 and 2")
}

func TestPersonPaymentRefusesInvalidInputWithoutEchoingIt(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	messageID := seedPaymentMessage(t, st)
	person := seedPaymentRecord(t, st, messageID)
	_, err := st.DB().ExecContext(ctx, st.Rebind(`UPDATE messages SET deleted_at = ? WHERE id = ?`), time.Now().UTC(), messageID)
	require.NoError(t, err)
	// Year 10000 in UTC.
	lateValidFrom, err := time.Parse(time.RFC3339, "9999-12-31T23:00:00-05:00")
	require.NoError(t, err)
	versions := func() (count int) {
		require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM person_payment_versions`).Scan(&count))
		return count
	}
	before := versions()
	for name, input := range map[string]store.PersonPaymentInput{
		"unknown method":       {MessageID: messageID, Instructions: store.PaymentInstructions{Method: "SYNTH-ACCT-A", Handle: "XX00-SYNTH"}},
		"handle missing":       {MessageID: messageID, Instructions: store.PaymentInstructions{Method: "venmo", Note: "SYNTH-ACCT-A"}},
		"wire on handle":       {MessageID: messageID, Instructions: store.PaymentInstructions{Method: "zelle", Handle: "XX00-SYNTH", Wire: wirePayment.Wire}},
		"no message":           {Instructions: wirePayment},
		"deleted message":      {MessageID: messageID, Instructions: wirePayment},
		"wire without value":   {MessageID: messageID, Instructions: store.PaymentInstructions{Method: "wire", Wire: &store.PaymentWire{Reference: "SYNTH-ACCT-A"}}},
		"valid_from past 9999": {MessageID: messageID, Instructions: wirePayment, ValidFrom: &lateValidFrom},
	} {
		_, err := st.WritePersonPaymentContext(ctx, person.ID, 0, &input)
		require.ErrorIs(t, err, store.ErrPaymentInput, name)
		assertNoPaymentSentinel(t, err.Error(), name)
	}
	_, err = st.WritePersonPaymentContext(ctx, person.ID, 0, &store.PersonPaymentInput{MessageID: messageID, Instructions: wirePayment, ValidFrom: &lateValidFrom})
	require.EqualError(t, err, "invalid payment record: valid_from must fall in the years 1 through 9999")
	// 2049 bytes of sentinel text: the refusal names the field, not its value.
	longNote := strings.Repeat("SYNTH-ACCT-A", 171)[:2049]
	_, err = st.WritePersonPaymentContext(ctx, person.ID, 0, &store.PersonPaymentInput{MessageID: messageID,
		Instructions: store.PaymentInstructions{Method: "zelle", Handle: "XX00-SYNTH", Note: longNote}})
	require.EqualError(t, err, "invalid payment record: note exceeds 2048 bytes")
	_, err = st.WritePersonPaymentContext(ctx, person.ID, 0, &store.PersonPaymentInput{MessageID: 999999, Instructions: wirePayment})
	require.ErrorIs(t, err, store.ErrPaymentInput)
	require.ErrorContains(t, err, "cite an archived message: no message with that ID")
	assertNoPaymentSentinel(t, err.Error(), "unknown message")
	_, err = st.WritePersonPaymentContext(ctx, person.ID, 0, nil)
	require.ErrorIs(t, err, store.ErrPaymentInput, "retire without a version")
	assert.Equal(t, before, versions(), "refused input writes no version")
}

func TestPersonPaymentsStayOutOfProfilesFollowMergeAndLeaveWithDelete(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	messageID := seedPaymentMessage(t, st)
	absorbed := seedPaymentRecord(t, st, messageID)
	survivor, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Survivor"})
	require.NoError(err)
	absorbed, err = st.GetPersonContext(ctx, absorbed.ID)
	require.NoError(err)

	for label, load := range map[string]func() (any, error){
		"profile":  func() (any, error) { return st.GetPersonProfileContext(ctx, absorbed.ID) },
		"semantic": func() (any, error) { return st.LoadPersonSemanticDocumentContext(ctx, absorbed.ID) },
		"vcard":    func() (any, error) { return st.LoadPersonVCardSnapshotContext(ctx, absorbed.ID) },
	} {
		value, err := load()
		require.NoError(err, label)
		assertNoPaymentSentinel(t, value, label)
	}

	_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID, ExpectedSurvivorRevision: survivor.Revision,
		ExpectedAbsorbedRevision: absorbed.Revision, IdempotencyKey: "payment-merge", Actor: "test",
	})
	require.NoError(err)
	versions, err := st.ListPersonPaymentsContext(ctx, survivor.ID)
	require.NoError(err)
	require.Len(versions, 1, "the survivor lists the absorbed person's payment")

	deleted := seedPaymentRecord(t, st, messageID)
	_, err = st.ListPersonPaymentsContext(ctx, deleted.ID)
	require.NoError(err)
	deleted, err = st.GetPersonContext(ctx, deleted.ID)
	require.NoError(err)
	require.NoError(st.DeletePersonContext(ctx, deleted.ID, deleted.Revision))
	var remaining, receipts int
	require.NoError(st.DB().QueryRowContext(ctx, st.Rebind(`SELECT COUNT(*) FROM person_payment_versions WHERE person_uid = ?`), deleted.VCardUID).Scan(&remaining))
	require.NoError(st.DB().QueryRowContext(ctx, st.Rebind(`SELECT COUNT(*) FROM person_payment_reads WHERE person_uid = ?`), deleted.VCardUID).Scan(&receipts))
	assert.Zero(remaining, "delete removes the person's versions")
	assert.Equal(1, receipts, "read receipts outlive the person")
}

func TestPersonPaymentListWithheldWhenReceiptFails(t *testing.T) {
	ctx := t.Context()
	// RAISE(ABORT) is SQLite trigger syntax.
	st := testutil.NewSQLiteTestStore(t)
	person := seedPaymentRecord(t, st, seedPaymentMessage(t, st))
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER block_payment_reads BEFORE INSERT ON person_payment_reads
		BEGIN SELECT RAISE(ABORT, 'receipt blocked'); END`)
	require.NoError(t, err)
	versions, err := st.ListPersonPaymentsContext(ctx, person.ID)
	require.ErrorContains(t, err, "receipt blocked")
	assert.Nil(t, versions)
}

// The saved sender label follows conversation policy like the owner's message
// view: chat senders without Full-room support stay blank, never an identifier.
func TestPersonPaymentSenderLabelFollowsConversationPolicy(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("beeper", "owner@example.test")
	require.NoError(t, err)
	person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Synthetic Payee"})
	require.NoError(t, err)
	for _, tc := range []struct {
		room        conversationpolicy.Tier
		sender      bool
		timed       bool
		wantLabel   string
		wantRefused bool
	}{
		{room: conversationpolicy.Full, sender: true, timed: true, wantLabel: "Synthetic full Sender <full-sender@example.test>"},
		{room: conversationpolicy.Cold, sender: true, timed: true},
		{room: conversationpolicy.Full, timed: true, wantRefused: true},
		{room: conversationpolicy.Full, sender: true, wantRefused: true},
	} {
		name := fmt.Sprintf("%s-sender-%t-time-%t", tc.room, tc.sender, tc.timed)
		label := string(tc.room)
		address := label + "-sender@example.test"
		conversation, err := st.EnsureConversation(ctx, source.ID, name, "Synthetic room")
		require.NoError(t, err, name)
		require.NoError(t, st.SetConversationPolicyOverride(ctx, source.ID, name, tc.room), name)
		message := &store.Message{SourceID: source.ID, ConversationID: conversation, SourceMessageID: name, MessageType: "beeper"}
		if tc.timed {
			message.SentAt = sql.NullTime{Time: paymentSentAt, Valid: true}
		}
		messageID, err := st.UpsertMessage(message)
		require.NoError(t, err, name)
		_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE messages SET received_at = NULL, internal_date = NULL
			WHERE id = ? AND sent_at IS NULL`), messageID)
		require.NoError(t, err, name)
		if tc.sender {
			senderID, err := st.EnsureParticipant(address, "Synthetic "+label+" Sender", "example.test")
			require.NoError(t, err, name)
			_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE messages SET sender_id = ? WHERE id = ?`), senderID, messageID)
			require.NoError(t, err, name)
			_, err = st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO message_recipients
				(message_id, participant_id, recipient_type, display_name, email_address) VALUES (?, ?, 'from', ?, ?)`),
				messageID, senderID, "Synthetic "+label+" Sender", address)
			require.NoError(t, err, name)
		}

		id, err := st.WritePersonPaymentContext(ctx, person.ID, 0, &store.PersonPaymentInput{MessageID: messageID, Instructions: wirePayment})
		if tc.wantRefused {
			require.ErrorIs(t, err, store.ErrPaymentInput, name)
			continue
		}
		require.NoError(t, err, name)
		versions, err := st.ListPersonPaymentsContext(ctx, person.ID)
		require.NoError(t, err, name)
		var cited *store.PersonPaymentVersion
		for i := range versions {
			if versions[i].ID == id {
				cited = &versions[i]
			}
		}
		require.NotNil(t, cited, name)
		assert.Equal(t, tc.wantLabel, cited.Sender, name)
		if tc.wantLabel == "" {
			raw, err := json.Marshal(cited)
			require.NoError(t, err, name)
			assert.NotContains(t, string(raw), address, name)
			assert.NotContains(t, string(raw), "Synthetic "+label+" Sender", name)
		}
	}
}

// An edit made through a merge survivor stays with the person whose version
// it replaced, so a split takes it back along with the history.
func TestPersonPaymentEditFollowsSplit(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	messageID := seedPaymentMessage(t, st)
	newPerson := func(address string) (int64, *store.Person) {
		participant, err := st.EnsureParticipant(address, "Synthetic "+address, "example.test")
		require.NoError(err)
		person, _, err := st.CreatePersonFromParticipant(participant)
		require.NoError(err)
		return participant, person
	}
	states := func(personID int64) map[int64]string {
		versions, err := st.ListPersonPaymentsContext(ctx, personID)
		require.NoError(err)
		got := map[int64]string{}
		for _, v := range versions {
			got[v.ID] = "current"
			if v.RetiredAt != nil && v.SupersededBy != nil {
				got[v.ID] = fmt.Sprintf("superseded by %d", *v.SupersededBy)
			}
		}
		return got
	}
	receipts := func() []string {
		rows, err := st.DB().QueryContext(ctx, `SELECT id, person_uid, version_count, read_at FROM person_payment_reads ORDER BY id`)
		require.NoError(err)
		defer func() { _ = rows.Close() }()
		var got []string
		for rows.Next() {
			var id, count int64
			var uid string
			var readAt time.Time
			require.NoError(rows.Scan(&id, &uid, &count, &readAt))
			got = append(got, fmt.Sprint(id, uid, count, readAt.UTC().Format(time.RFC3339Nano)))
		}
		require.NoError(rows.Err())
		return got
	}

	_, survivor := newPerson("survivor@example.test")
	absorbedParticipant, absorbed := newPerson("absorbed@example.test")
	v1, err := st.WritePersonPaymentContext(ctx, absorbed.ID, 0, &store.PersonPaymentInput{MessageID: messageID, Instructions: wirePayment})
	require.NoError(err)
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID, ExpectedSurvivorRevision: survivor.Revision,
		ExpectedAbsorbedRevision: absorbed.Revision, IdempotencyKey: "payment-split-merge", Actor: "test",
	})
	require.NoError(err)
	v2, err := st.WritePersonPaymentContext(ctx, survivor.ID, v1, &store.PersonPaymentInput{
		MessageID: messageID, Instructions: store.PaymentInstructions{Method: "zelle", Handle: "payee@example.test"},
	})
	require.NoError(err)
	edited := map[int64]string{v1: fmt.Sprintf("superseded by %d", v2), v2: "current"}
	assert.Equal(edited, states(survivor.ID), "without a split the survivor lists the edit as current")

	before := receipts()
	source, err := st.GetPersonContext(ctx, survivor.ID)
	require.NoError(err)
	split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
		SourcePersonID: survivor.ID, MergeID: merged.Merge.ID, ParticipantIDs: []int64{absorbedParticipant},
		ExpectedSourceRevision: source.Revision, IdempotencyKey: "payment-split", Actor: "test",
	})
	require.NoError(err)
	require.True(split.ExactReversal)
	assert.Equal(edited, states(split.NewPerson.ID), "the split-out person keeps its edited version and history")
	assert.Empty(states(survivor.ID), "the survivor keeps none of the split-out person's versions")

	var versions int
	require.NoError(st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM person_payment_versions`).Scan(&versions))
	assert.Equal(2, versions, "a split deletes no version")
	assert.Subset(receipts(), before, "earlier read receipts are unchanged")
}
