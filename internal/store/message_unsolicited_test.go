package store_test

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

const adSender = "no-reply@offers.example.test"
const adBody = "Save 20% today! Shop now."

func priorContactMail(t *testing.T, f *storetest.Fixture) int64 {
	t.Helper()
	return senderRelationshipMessage(t, f, false, "to", adSender)
}

func outreachRaw(t *testing.T, f *storetest.Fixture, id int64, subject, body, extra string) {
	t.Helper()
	raw := fmt.Sprintf("From: %s\r\nTo: owner@example.com\r\nDate: Tue, 20 Oct 2026 12:00:00 +0000\r\nSubject: %s\r\nList-Unsubscribe: <mailto:unsubscribe@offers.example.test>\r\n%s\r\n%s", adSender, subject, extra, body)
	require.NoError(t, f.Store.UpsertMessageRaw(id, []byte(raw)))
}

func checkContact(t *testing.T, f *storetest.Fixture, id int64, rule bool, reason string) {
	t.Helper()
	verdict, err := f.Store.EvaluateMessageUnsolicitedContext(t.Context(), id, rule)
	require.NoError(t, err)
	want := "not_unsolicited"
	if reason == "classifier" {
		want = "unsolicited"
	}
	assert.Equal(t, want, verdict.Label)
	assert.Equal(t, reason, verdict.Reason)
	assert.Equal(t, rule, verdict.AutomatedOutreachRule)
	assert.True(t, verdict.Evaluated)
	assert.NotNil(t, verdict.EvaluatedAt)
	got, err := f.Store.MessageUnsolicitedContext(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, verdict, got)
}

func contactExec(t *testing.T, f *storetest.Fixture, query string, args ...any) {
	t.Helper()
	_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(query), args...)
	require.NoError(t, err)
}

func completeContactFull(t *testing.T, f *storetest.Fixture, sourceID int64, cursor string) {
	t.Helper()
	execution, err := f.Store.AcquireSyncExecutionContext(t.Context(), sourceID)
	require.NoError(t, err)
	defer func() { require.NoError(t, execution.Release()) }()
	fingerprint := store.GmailFullRequestFingerprint("gmail", "", 0, false, false, false)
	run, err := execution.StartSyncWithRequestContext(t.Context(), "full", "", fingerprint)
	require.NoError(t, err)
	require.NoError(t, f.Store.CompleteSyncAndUpdateSourceCursorContext(t.Context(), run, sourceID, cursor))
}

func TestPriorContactLocalRule(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	id := priorContactMail(t, f)
	_, err := f.Store.MessageUnsolicitedContext(ctx, id+100)
	require.ErrorIs(t, err, store.ErrMessageNotFound)
	_, err = f.Store.EvaluateMessageUnsolicitedContext(ctx, id+100, true)
	require.ErrorIs(t, err, store.ErrMessageNotFound)
	result, err := f.Store.MessageUnsolicitedContext(ctx, id)
	require.NoError(t, err)
	assert.False(t, result.Evaluated)
	var count int
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM message_unsolicited").Scan(&count))
	assert.Zero(t, count)

	const bulk = "Precedence: bulk\r\n"
	outreachRaw(t, f, id, "Flash sale", adBody, bulk)
	checkContact(t, f, id, true, "fail_open") // No completed sync.
	completeContactFull(t, f, f.Source.ID, "baseline")
	before, err := f.Store.GetLatestSyncContext(ctx, f.Source.ID, 0)
	require.NoError(t, err)
	source, err := f.Store.GetSourceByIDContext(ctx, f.Source.ID)
	require.NoError(t, err)
	contactExec(t, f, "UPDATE messages SET subject='Flash sale',snippet='Save 20%' WHERE id=?", id)
	message := f.GetMessageFields(id)
	checkContact(t, f, id, false, "fail_open")
	checkContact(t, f, id, true, "classifier")
	after, err := f.Store.GetLatestSyncContext(ctx, f.Source.ID, 0)
	require.NoError(t, err)
	assert.Equal(t, before, after)
	assert.Equal(t, message, f.GetMessageFields(id))
	current, err := f.Store.GetSourceByIDContext(ctx, f.Source.ID)
	require.NoError(t, err)
	assert.Equal(t, source, current)
	for _, tc := range []struct{ subject, body, extra string }{
		{"Flash sale", "Could you help me with my order?", bulk},
		{"Flash sale", adBody + " I want to buy your product.", bulk},
		{"Can I get a quote?", adBody, bulk},
		{"Flash sale", adBody, ""},
		{"Flash sale", adBody, bulk + "List-ID: updates <offers.example.test>\r\n"},
		{"Flash sale", adBody, bulk + "Reply-To: person@example.test\r\n"},
	} {
		outreachRaw(t, f, id, tc.subject, tc.body, tc.extra)
		checkContact(t, f, id, true, "fail_open")
	}
	require.NoError(t, f.Store.UpsertMessageRaw(id, []byte("unreadable")))
	checkContact(t, f, id, true, "fail_open")
	outreachRaw(t, f, id, "Flash sale", adBody, bulk)
	checkContact(t, f, id, true, "classifier")
	contactExec(t, f, "UPDATE messages SET list_id='offers.example.test' WHERE id=?", id)
	checkContact(t, f, id, true, "fail_open")
	contactExec(t, f, "UPDATE messages SET list_id=NULL WHERE id=?", id)
	prior := senderRelationshipMessage(t, f, true, "to", "another@example.org")
	contactExec(t, f, "UPDATE message_recipients SET email_address=NULL WHERE message_id=? AND recipient_type='to'", prior)
	checkContact(t, f, id, true, "fail_open")
	contactExec(t, f, "UPDATE message_recipients SET email_address='another@example.org' WHERE message_id=? AND recipient_type='to'", prior)
	checkContact(t, f, id, true, "classifier")
	_, err = f.Store.StartSyncContext(ctx, f.Source.ID, "incremental")
	require.NoError(t, err)
	checkContact(t, f, id, true, "fail_open")
	contactExec(t, f, "UPDATE sync_runs SET status='completed', completed_at=CURRENT_TIMESTAMP, errors_count=1 WHERE source_id=?", f.Source.ID)
	checkContact(t, f, id, true, "fail_open")
}

func TestPriorContactOrderedExclusions(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	id := priorContactMail(t, f)
	outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
	completeContactFull(t, f, f.Source.ID, "baseline")
	require.NoError(t, f.Store.AddAccountIdentityContext(ctx, f.Source.ID, "me@example.test", "manual"))
	in := store.TriageFeedbackInput{Source: "human", Category: "unsolicited", IdentifierType: "domain", Note: "Known vendor"}
	for _, invalid := range []string{"@example.test", "https://example.test", "example.test/path", "example.test:80"} {
		in.Identifier = invalid
		_, err := f.Store.RecordTriageFeedbackContext(ctx, in)
		require.ErrorIs(t, err, store.ErrInvalidTriageFeedback)
	}
	for _, domain := range []string{"example.test", "www.offers.example.test", "sub.offers.example.test"} {
		in.Identifier = domain
		_, err := f.Store.RecordTriageFeedbackContext(ctx, in)
		require.NoError(t, err)
	}
	checkContact(t, f, id, true, "classifier")
	in.Identifier = "OFFERS.Example.Test"
	row, err := f.Store.RecordTriageFeedbackContext(ctx, in)
	require.NoError(t, err)
	list, err := f.Store.TriageExclusionsContext(ctx, store.TriageFilter{IdentifierType: "domain", Identifier: "offers.example.test"})
	require.NoError(t, err)
	require.Len(t, list.Exclusions, 1)
	assert.Equal(t, in.Note, list.Exclusions[0].Note)
	assert.True(t, row.CreatedAt.Equal(list.Exclusions[0].CreatedAt))
	got, err := f.Store.MessageUnsolicitedContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "not_unsolicited", got.Label)
	assert.Equal(t, "excluded", got.Reason)
	require.NoError(t, f.Store.RemoveTriageExclusionContext(ctx, row.ID))
	got, err = f.Store.MessageUnsolicitedContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, "classifier", got.Reason, "reading must not rewrite the stored snapshot")
	senderRelationshipMessage(t, f, true, "bcc", adSender)
	checkContact(t, f, id, true, "prior_contact")
	person := f.EnsureParticipant(adSender, "Sender", "example.com")
	_, _, err = f.Store.CreatePersonFromParticipant(person)
	require.NoError(t, err)
	checkContact(t, f, id, true, "person_bound")
	in.IdentifierType, in.Identifier = "email", "NO-REPLY@offers.example.test"
	_, err = f.Store.RecordTriageFeedbackContext(ctx, in)
	require.NoError(t, err)
	checkContact(t, f, id, true, "excluded")
	require.NoError(t, f.Store.AddAccountIdentityContext(ctx, f.Source.ID, "owner@offers.example.test", "manual"))
	checkContact(t, f, id, true, "same_org")
	contactExec(t, f, "UPDATE messages SET sent_at=NULL WHERE id=?", id)
	checkContact(t, f, id, true, "fail_open")
}

func TestPriorContactUpgrade(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	id := priorContactMail(t, f)
	in := correction(adSender)
	in.Category = store.TriageCategoryUnsolicited
	_, err := f.Store.RecordTriageFeedbackContext(ctx, in)
	require.NoError(t, err)
	contactExec(t, f, "DROP TABLE message_unsolicited")
	contactExec(t, f, "ALTER TABLE triage_feedback DROP COLUMN note")
	contactExec(t, f, "UPDATE archive_metadata SET value='73' WHERE key='schema_version'")
	require.NoError(t, f.Store.InitSchemaUnlessCurrentContext(ctx))
	require.NoError(t, f.Store.ValidateSchemaContext(ctx))
	list, err := f.Store.TriageExclusionsContext(ctx, store.TriageFilter{Category: in.Category})
	require.NoError(t, err)
	require.Len(t, list.Exclusions, 1)
	assert.Empty(t, list.Exclusions[0].Note)
	checkContact(t, f, id, true, "excluded")
	contactExec(t, f, "DELETE FROM messages WHERE id=?", id)
	var count int
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM message_unsolicited").Scan(&count))
	assert.Zero(t, count)
}

func TestPriorContactTimeAndDomain(t *testing.T) {
	for _, tc := range []struct {
		name, address string
		sent          bool
	}{
		{"exact", adSender, true}, {"domain", "other@OFFERS.example.test", true}, {"thread", adSender, false}, {"domain thread", "other@offers.example.test", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New(t)
			id := priorContactMail(t, f)
			senderRelationshipMessage(t, f, true, "to", "a@www.offers.example.test", "b@example.test")
			other := senderRelationshipMessage(t, f, tc.sent, "to", tc.address)
			date := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
			for _, offset := range []time.Duration{time.Hour, 0, -time.Hour} {
				contactExec(t, f, "UPDATE messages SET sent_at=? WHERE id=?", date.Add(offset), other)
				want := "prior_contact"
				if offset > 0 && !tc.sent {
					want = "fail_open"
				}
				checkContact(t, f, id, true, want)
			}
			contactExec(t, f, "UPDATE messages SET sent_at=NULL WHERE id=?", other)
			checkContact(t, f, id, true, "prior_contact")
		})
	}
}

func TestPriorContactDeletedHistory(t *testing.T) {
	for _, tc := range []struct {
		name, column string
		sent         bool
		want         string
	}{
		{"provider thread", "deleted_from_source_at", false, "prior_contact"},
		{"provider sent domain", "deleted_from_source_at", true, "prior_contact"},
		{"local thread", "deleted_at", false, "fail_open"},
		{"local sent domain", "deleted_at", true, "fail_open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New(t)
			id := priorContactMail(t, f)
			senderRelationshipMessage(t, f, true, "to", "unrelated@example.test")
			other := senderRelationshipMessage(t, f, tc.sent, "to", "other@offers.example.test")
			contactExec(t, f, "UPDATE messages SET "+tc.column+"=CURRENT_TIMESTAMP WHERE id=?", other)
			checkContact(t, f, id, false, tc.want)
		})
	}
}

func TestPriorContactLatestIncrementalFailsOpen(t *testing.T) {
	for _, skip := range []bool{false, true} {
		t.Run(fmt.Sprintf("skip_spam_%t", skip), func(t *testing.T) {
			f := storetest.New(t)
			id := priorContactMail(t, f)
			outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
			completeContactFull(t, f, f.Source.ID, "baseline")
			checkContact(t, f, id, true, "classifier")
			execution, err := f.Store.AcquireSyncExecutionContext(t.Context(), f.Source.ID)
			require.NoError(t, err)
			fingerprint := store.GmailFullRequestFingerprint("gmail", "", 0, false, skip, false)
			run, err := execution.StartSyncWithRequestContext(t.Context(), "incremental", "", fingerprint)
			require.NoError(t, err)
			require.NoError(t, f.Store.CompleteSyncAndUpdateSourceCursorContext(t.Context(), run, f.Source.ID, "advanced"))
			require.NoError(t, execution.Release())
			status, err := f.Store.MessageUnsolicitedContext(t.Context(), id)
			require.NoError(t, err)
			assert.Equal(t, "fail_open", status.Reason)
			checkContact(t, f, id, true, "fail_open")
		})
	}
}

func TestPriorContactFailedWebhookFailsOpen(t *testing.T) {
	f := storetest.New(t)
	id := priorContactMail(t, f)
	outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
	completeContactFull(t, f, f.Source.ID, "baseline")
	checkContact(t, f, id, true, "classifier")
	_, err := f.Store.StartSyncContext(t.Context(), f.Source.ID, "webhook")
	require.NoError(t, err)
	checkContact(t, f, id, true, "fail_open")
}

func TestPriorContactScopeAndBudget(t *testing.T) {
	f := storetest.New(t)
	id := priorContactMail(t, f)
	f.Store.SetMaxSenderRelationshipMessagesForTest(1)
	for range 2 {
		send := senderRelationshipMessage(t, f, true, "to", adSender)
		contactExec(t, f, "UPDATE messages SET sent_at=NULL WHERE id=?", send)
	}
	checkContact(t, f, id, true, "fail_open")
}

func TestPriorContactDomainBudget(t *testing.T) {
	f := storetest.New(t)
	id := priorContactMail(t, f)
	outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
	completeContactFull(t, f, f.Source.ID, "baseline")
	f.Store.SetMaxSenderRelationshipMessagesForTest(2)
	for i, address := range []string{"one.person@other.example.test", "two+tag@other.example.test", "three-name@other.example.test"} {
		other := senderRelationshipMessage(t, f, true, "to", address)
		conv, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, fmt.Sprintf("unrelated-%d", i), "Unrelated")
		require.NoError(t, err)
		contactExec(t, f, "UPDATE messages SET conversation_id=? WHERE id=?", conv, other)
	}
	checkContact(t, f, id, true, "classifier")
	broken := senderRelationshipMessage(t, f, true, "to", "broken@else.example.test")
	conv, err := f.Store.EnsureConversation(t.Context(), f.Source.ID, "broken-thread", "Broken")
	require.NoError(t, err)
	contactExec(t, f, "UPDATE messages SET conversation_id=? WHERE id=?", conv, broken)
	contactExec(t, f, "UPDATE message_recipients SET email_address='broken@@else.example.test' WHERE message_id=? AND recipient_type='to'", broken)
	checkContact(t, f, id, true, "fail_open")
	contactExec(t, f, "UPDATE message_recipients SET email_address='broken@else.example.test' WHERE message_id=? AND recipient_type='to'", broken)
	for _, address := range []string{"one@offers.example.test.invalid", "two@offers.example.test.invalid", "three@offers.example.test.invalid"} {
		senderRelationshipMessage(t, f, true, "to", address)
	}
	checkContact(t, f, id, true, "fail_open")
}

func TestPriorContactMissingThreadEnvelope(t *testing.T) {
	f := storetest.New(t)
	id := priorContactMail(t, f)
	outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
	completeContactFull(t, f, f.Source.ID, "baseline")
	other := senderRelationshipMessage(t, f, false, "to", "someone@else.example.test")
	checkContact(t, f, id, true, "classifier")
	contactExec(t, f, "UPDATE message_recipients SET email_address=NULL WHERE message_id=? AND recipient_type='to'", other)
	checkContact(t, f, id, true, "fail_open")
}

func TestPriorContactScopedChats(t *testing.T) {
	for _, tc := range []struct{ kind, handle, other string }{
		{"slack", "T1:U1", "T2:U1"}, {"signal", "+12025550123", "+12025550124"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			f := storetest.New(t)
			ctx := t.Context()
			source, err := f.Store.GetOrCreateSourceContext(ctx, tc.kind, "account@example.test")
			require.NoError(t, err)
			f.Source = source
			owner := f.EnsureParticipant("owner@example.com", "Owner", "example.com")
			conv, err := f.Store.EnsureConversationWithType(f.Source.ID, "dm", "direct_chat", "DM")
			require.NoError(t, err)
			var peer int64
			if tc.kind == "slack" {
				require.NoError(t, f.Store.SetConversationPolicyOverride(ctx, source.ID, "dm", conversationpolicy.Full))
				member, err := f.Store.ResolveConversationParticipantContext(ctx, conv, store.ConversationParticipantIdentity{IdentifierType: tc.kind, IdentifierValue: tc.handle})
				require.NoError(t, err)
				peer = member.ParticipantID
			} else {
				peer, err = f.Store.EnsureParticipantByPhone(ctx, tc.handle, "Peer", tc.kind)
				require.NoError(t, err)
			}
			for _, p := range []int64{owner, peer} {
				require.NoError(t, f.Store.EnsureConversationParticipant(conv, p, "member"))
			}
			dm := func(from int64, at time.Time) int64 {
				msg := f.NewMessage().WithSentAt(at).WithIsFromMe(from == owner).Build()
				msg.ConversationID, msg.MessageType = conv, tc.kind
				msg.SenderID = sql.NullInt64{Int64: from, Valid: true}
				id, err := f.Store.PersistMessage(&store.MessagePersistData{Message: msg})
				require.NoError(t, err)
				return id
			}
			now := time.Now().UTC()
			id := dm(peer, now)
			dm(owner, now.Add(time.Hour))
			in := store.TriageFeedbackInput{IdentifierType: tc.kind, Identifier: tc.other, Category: "unsolicited", Source: "human"}
			_, err = f.Store.RecordTriageFeedbackContext(ctx, in)
			require.NoError(t, err)
			checkContact(t, f, id, true, "prior_contact")
			dm(owner, now.Add(-time.Hour))
			checkContact(t, f, id, true, "prior_contact")
			in.Identifier = tc.handle
			_, err = f.Store.RecordTriageFeedbackContext(ctx, in)
			require.NoError(t, err)
			checkContact(t, f, id, true, "excluded")
			third := f.EnsureParticipant("extra@example.com", "Third", "example.com")
			require.NoError(t, f.Store.EnsureConversationParticipant(conv, third, "member"))
			checkContact(t, f, id, true, "fail_open")
		})
	}
}

// A change committed with the verdict models an exclusion arriving after the
// evaluation snapshot but before its result is returned.
func TestPriorContactEvaluateRechecksExclusion(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	id := priorContactMail(t, f)
	outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
	completeContactFull(t, f, f.Source.ID, "baseline")
	row, err := f.Store.RecordTriageFeedbackContext(ctx, store.TriageFeedbackInput{
		Source: "human", Category: "unsolicited", IdentifierType: "domain", Identifier: "offers.example.test",
	})
	require.NoError(t, err)
	require.NoError(t, f.Store.RemoveTriageExclusionContext(ctx, row.ID))
	contactExec(t, f, fmt.Sprintf(`CREATE TRIGGER restore_exclusion AFTER INSERT ON message_unsolicited
		BEGIN UPDATE triage_feedback SET removed_at=NULL WHERE id=%d; END`, row.ID))
	got, err := f.Store.EvaluateMessageUnsolicitedContext(ctx, id, true)
	require.NoError(t, err)
	assert.Equal(t, "not_unsolicited", got.Label)
	assert.Equal(t, "excluded", got.Reason)
	var stored string
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, "SELECT label FROM message_unsolicited WHERE message_id=?", id).Scan(&stored))
	assert.Equal(t, "unsolicited", stored)
	status, err := f.Store.MessageUnsolicitedContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, status, got)
}

func TestPriorContactStatusRechecksEvidence(t *testing.T) {
	for _, evidence := range []string{"send", "person", "own domain", "incomplete sync"} {
		t.Run(evidence, func(t *testing.T) {
			f := storetest.New(t)
			id := priorContactMail(t, f)
			outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
			completeContactFull(t, f, f.Source.ID, "baseline")
			var err error
			checkContact(t, f, id, true, "classifier")
			want := "prior_contact"
			switch evidence {
			case "send":
				senderRelationshipMessage(t, f, true, "to", adSender)
			case "person":
				person := f.EnsureParticipant(adSender, "Sender", "example.test")
				_, _, err = f.Store.CreatePersonFromParticipant(person)
				require.NoError(t, err)
				want = "person_bound"
			case "own domain":
				require.NoError(t, f.Store.AddAccountIdentityContext(t.Context(), f.Source.ID, "owner@offers.example.test", "manual"))
				want = "same_org"
			case "incomplete sync":
				_, err = f.Store.StartSyncContext(t.Context(), f.Source.ID, "incremental")
				require.NoError(t, err)
				want = "fail_open"
			}
			got, err := f.Store.MessageUnsolicitedContext(t.Context(), id)
			require.NoError(t, err)
			assert.Equal(t, "not_unsolicited", got.Label)
			assert.Equal(t, want, got.Reason)
		})
	}
}

func TestPriorContactCoverageIncomplete(t *testing.T) {
	for _, tc := range []string{"bounded", "other source", "same cursor bounded", "cursor mismatch", "unsupported mail", "filtered baseline"} {
		t.Run(tc, func(t *testing.T) {
			f := storetest.New(t)
			id := priorContactMail(t, f)
			outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
			if tc != "bounded" && tc != "filtered baseline" {
				completeContactFull(t, f, f.Source.ID, "baseline")
				checkContact(t, f, id, true, "classifier")
			}
			switch tc {
			case "bounded", "same cursor bounded", "filtered baseline":
				execution, err := f.Store.AcquireSyncExecutionContext(t.Context(), f.Source.ID)
				require.NoError(t, err)
				fingerprint := store.GmailFullRequestFingerprint("gmail", "from:example.test", 0, false, false, false)
				run, err := execution.StartSyncWithRequestContext(t.Context(), "full", "", fingerprint)
				require.NoError(t, err)
				if tc == "filtered baseline" {
					require.NoError(t, f.Store.CompleteSyncAndUpdateSourceCursorContext(t.Context(), run, f.Source.ID, "baseline"))
				} else {
					require.NoError(t, f.Store.CompleteSyncAndPreserveSourceCursorContext(t.Context(), run, f.Source.ID, "baseline"))
				}
				require.NoError(t, execution.Release())
			case "other source":
				other, err := f.Store.GetOrCreateSourceContext(t.Context(), "gmail", "other@example.test")
				require.NoError(t, err)
				checkContact(t, f, id, true, "fail_open")
				completeContactFull(t, f, other.ID, "other-baseline")
				checkContact(t, f, id, true, "classifier")
				run, err := f.Store.StartSyncContext(t.Context(), other.ID, "incremental")
				require.NoError(t, err)
				require.NoError(t, f.Store.CompleteSyncAndUpdateSourceCursorContext(t.Context(), run, other.ID, "advanced"))
				checkContact(t, f, id, true, "fail_open")
				run, err = f.Store.StartSyncContext(t.Context(), other.ID, "full")
				require.NoError(t, err)
				require.NoError(t, f.Store.CompleteSyncAndPreserveSourceCursorContext(t.Context(), run, other.ID, "advanced"))
			case "cursor mismatch":
				contactExec(t, f, "UPDATE sources SET sync_cursor='changed' WHERE id=?", f.Source.ID)
			case "unsupported mail":
				_, err := f.Store.GetOrCreateSourceContext(t.Context(), "imap", "other@example.test")
				require.NoError(t, err)
			}
			got, err := f.Store.MessageUnsolicitedContext(t.Context(), id)
			require.NoError(t, err)
			if tc != "bounded" && tc != "filtered baseline" {
				assert.Equal(t, "fail_open", got.Reason)
			}
			checkContact(t, f, id, true, "fail_open")
		})
	}
}

func TestPriorContactIncompleteCoverageKeepsGuardOrder(t *testing.T) {
	f := storetest.New(t)
	id := priorContactMail(t, f)
	senderRelationshipMessage(t, f, true, "to", adSender)
	checkContact(t, f, id, true, "prior_contact")
	_, err := f.Store.RecordTriageFeedbackContext(t.Context(), store.TriageFeedbackInput{Source: "human", Category: "unsolicited", IdentifierType: "email", Identifier: adSender})
	require.NoError(t, err)
	checkContact(t, f, id, true, "excluded")
}

func TestPriorContactNormalizedHistoricalDomain(t *testing.T) {
	for _, address := range []string{"buyer@öffers.example.test", `"buyer@local"@xn--ffers-iua.example.test`} {
		t.Run(address, func(t *testing.T) {
			f := storetest.New(t)
			id := senderRelationshipMessage(t, f, false, "to", "no-reply@xn--ffers-iua.example.test")
			senderRelationshipMessage(t, f, true, "to", address)
			checkContact(t, f, id, false, "prior_contact")
		})
	}
}

// These envelopes exercise the SQL filter and the real mailbox normalizer together.
func TestPriorContactEnvelopePrefilter(t *testing.T) {
	for _, tc := range []struct{ name, sender, envelope, want string }{
		{"quoted", adSender, `"a@b"@offers.example.test`, "prior_contact"},
		{"display", adSender, "Name <a@offers.example.test>", "prior_contact"},
		{"uppercase", adSender, "a@OFFERS.EXAMPLE.TEST", "prior_contact"},
		{"unicode", "no-reply@xn--ffers-iua.example.test", "a@öffers.example.test", "prior_contact"},
		{"percent", "no-reply@xn--ffers-iua.example.test", "a@%C3%B6ffers.example.test", "prior_contact"},
		{"www recipient", adSender, "a@www.offers.example.test", "classifier"},
		{"www sender", "no-reply@www.offers.example.test", "a@offers.example.test", "classifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New(t)
			id := senderRelationshipMessage(t, f, false, "to", tc.sender)
			outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
			if tc.sender != adSender {
				raw := fmt.Sprintf("From: %s\r\nTo: owner@example.test\r\nDate: Tue, 20 Oct 2026 12:00:00 +0000\r\nSubject: Flash sale\r\nList-Unsubscribe: <mailto:unsubscribe@example.test>\r\nPrecedence: bulk\r\n\r\n%s", tc.sender, adBody)
				require.NoError(t, f.Store.UpsertMessageRaw(id, []byte(raw)))
			}
			completeContactFull(t, f, f.Source.ID, "baseline")
			other := senderRelationshipMessage(t, f, true, "to", "other@else.example.test")
			contactExec(t, f, "UPDATE message_recipients SET email_address=? WHERE message_id=? AND recipient_type='to'", tc.envelope, other)
			checkContact(t, f, id, true, tc.want)
		})
	}
}

func TestPriorContactCoverageRecovery(t *testing.T) {
	for _, tc := range []struct {
		name          string
		skip, refresh bool
	}{{"skip spam", true, false}, {"refresh labels", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := storetest.New(t)
			id := priorContactMail(t, f)
			outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
			execution, err := f.Store.AcquireSyncExecutionContext(t.Context(), f.Source.ID)
			require.NoError(t, err)
			fingerprint := store.GmailFullRequestFingerprint("gmail", "", 0, false, tc.skip, tc.refresh)
			run, err := execution.StartSyncWithRequestContext(t.Context(), "full", "", fingerprint)
			require.NoError(t, err)
			require.NoError(t, f.Store.CompleteSyncAndUpdateSourceCursorContext(t.Context(), run, f.Source.ID, "filtered"))
			require.NoError(t, execution.Release())
			checkContact(t, f, id, true, "fail_open")
		})
	}
	f := storetest.New(t)
	id := priorContactMail(t, f)
	outreachRaw(t, f, id, "Flash sale", adBody, "Precedence: bulk\r\n")
	completeContactFull(t, f, f.Source.ID, "baseline")
	completeContactFull(t, f, f.Source.ID, "errors")
	contactExec(t, f, "UPDATE sync_runs SET errors_count=1 WHERE id=(SELECT MAX(id) FROM sync_runs WHERE source_id=?)", f.Source.ID)
	run, err := f.Store.StartSyncContext(t.Context(), f.Source.ID, "incremental")
	require.NoError(t, err)
	require.NoError(t, f.Store.CompleteSyncAndUpdateSourceCursorContext(t.Context(), run, f.Source.ID, "incremental"))
	checkContact(t, f, id, true, "fail_open")
	completeContactFull(t, f, f.Source.ID, "recovered")
	checkContact(t, f, id, true, "classifier")
}

func TestPriorContactPrefilterPostgres(t *testing.T) {
	dbURL := os.Getenv("MSGVAULT_TEST_DB")
	if !strings.HasPrefix(dbURL, "postgres://") && !strings.HasPrefix(dbURL, "postgresql://") {
		t.Skip("PostgreSQL prefilter regression")
	}
	TestPriorContactEnvelopePrefilter(t)
	TestPriorContactDomainBudget(t)
}
