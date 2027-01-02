package savedcontact_test

import (
	"bytes"
	"database/sql"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/store/sqltrace"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/carddavfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/timeline"
)

// curatedContact saves value on an existing person and returns that person.
func curatedContact(f *storetest.Fixture, kind store.ContactAddressKind, value string, service *string) int64 {
	existing, err := f.Store.CreateStandalonePersonContext(f.T.Context(),
		store.PersonCreateInput{Name: "Existing Example"})
	require.NoError(f.T, err)
	_, err = f.Store.AddPersonContactPointContext(f.T.Context(), existing.ID, store.PersonContactPointInput{
		AddressKind: kind, ServiceSlug: service, OriginalValue: value,
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(f.T, err)
	return existing.ID
}

// telegramObservedPhone records value as a Telegram phone observation, as a
// bridge import does for a contact's phone number.
func telegramObservedPhone(f *storetest.Fixture, value string) {
	participantID := f.EnsureParticipant("primary@example.org", "Existing Example", "example.org")
	_, err := f.Store.RecordContactObservationContext(f.T.Context(), participantID,
		store.ParticipantContactObservationInput{
			AddressKind: store.ContactAddressPhone, ServiceSlug: new("telegram"), OriginalValue: value,
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation},
		})
	require.NoError(f.T, err)
}

func upsertPairCandidate(
	t *testing.T, st *store.Store, left, right int64,
) *store.IdentityMatchCandidate {
	t.Helper()
	require := require.New(t)

	candidate, _, err := st.UpsertIdentityMatchCandidateContext(
		t.Context(), store.IdentityMatchCandidateInput{
			LeftKind: store.IdentityMatchParticipant, LeftID: left,
			RightKind: store.IdentityMatchParticipant, RightID: right,
			Basis:           store.IdentityMatchStableProviderID,
			NormalizedValue: new("beeper:@alice:beeper.local"),
			State:           store.IdentityMatchStateCandidate,
			Source:          store.ProvenanceArchiveObservation,
		})
	require.NoError(err, "UpsertIdentityMatchCandidateContext")
	return candidate
}

func policyObservationFixture(t *testing.T) (*store.Store, int64, int64) {
	t.Helper()
	s := testutil.NewTestStore(t)
	s.DB().SetMaxOpenConns(1)
	_, err := s.ConfigureConversationPolicy(t.Context(), conversationpolicy.RecommendedSettings(), time.Now())
	require.NoError(t, err)
	source, err := s.GetOrCreateSource("beeper", "observation-account")
	require.NoError(t, err)
	full, err := s.EnsureConversation(t.Context(), source.ID, "full", "Full")
	require.NoError(t, err)
	require.NoError(t, s.SetConversationPolicyOverride(t.Context(), source.ID, "full", conversationpolicy.Full))
	return s, source.ID, full
}

func assertSavedOwner(t *testing.T, st *store.Store, id, owner int64) {
	t.Helper()
	p, err := st.PersonForParticipantsContext(t.Context(), []int64{id})
	require.NoError(t, err)
	require.NotNil(t, p)
	assert.Equal(t, owner, p.ID)
}

func TestSavedContactServicePhone(t *testing.T) {
	for _, service := range []string{"whatsapp", "imessage"} {
		t.Run(service, func(t *testing.T) {
			f := storetest.New(t)
			const phone = "+12025550143"
			owner := curatedContact(f, store.ContactAddressPhone, phone, new(service))
			id, err := f.Store.EnsurePhoneParticipantContext(t.Context(), phone, "Dana")
			require.NoError(t, err)
			require.NoError(t, f.Store.CompleteSync(f.StartSync(), ""))
			assertSavedOwner(t, f.Store, id, owner)
		})
	}
}

// A shared address matches nobody, so a pass must not retry it per sender.
func TestSavedContactSharedAddressQueries(t *testing.T) {
	queries := func(t *testing.T, shared int) int {
		t.Helper()
		f := storetest.New(t)
		for i := range shared {
			email := fmt.Sprintf("shared%d@example.com", i)
			f.EnsureParticipant(email, "Shared", "example.com")
			curatedContact(f, store.ContactAddressEmail, email, nil)
			curatedContact(f, store.ContactAddressEmail, email, nil)
		}
		var logs bytes.Buffer
		previous := slog.Default()
		sqltrace.Configure(sqltrace.Options{FullTrace: true})
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
		defer func() {
			slog.SetDefault(previous)
			sqltrace.Configure(sqltrace.Options{})
		}()
		f.Store.AttachSavedContacts(t.Context())
		return strings.Count(logs.String(), "stmt=")
	}
	one := queries(t, 1)
	require.Positive(t, one)
	assert.Equal(t, one, queries(t, 2))
}

func TestSavedContactUnmatched(t *testing.T) {
	for _, scenario := range []string{"shared", "formatted", "referenced"} {
		t.Run(scenario, func(t *testing.T) {
			f := storetest.New(t)
			ctx := t.Context()
			const phone = "+12025550143"
			p, err := f.Store.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Dana Kim"})
			require.NoError(t, err)
			envelope := store.ValueEnvelopeInput{Source: store.ProvenanceUser}
			if scenario == "referenced" {
				ref := "example-import"
				envelope = store.ValueEnvelopeInput{Source: store.ProvenanceEnrichment, SourceRef: &ref}
			}
			_, err = f.Store.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressPhone, OriginalValue: phone, Envelope: envelope})
			require.NoError(t, err)
			switch scenario {
			case "shared":
				curatedContact(f, store.ContactAddressPhone, phone, nil)
			case "formatted":
				curatedContact(f, store.ContactAddressPhone, "+1 202 555 0143", new("telegram"))
			}
			id, err := f.Store.EnsurePhoneParticipantContext(ctx, phone, "Dana")
			require.NoError(t, err)
			require.NoError(t, f.Store.CompleteSync(f.StartSync(), ""))
			owner, err := f.Store.PersonForParticipantsContext(ctx, []int64{id})
			require.NoError(t, err)
			assert.Nil(t, owner)
			if scenario == "formatted" {
				_, created, err := f.Store.CreatePersonFromParticipantWithDisplayNameContext(ctx, id, nil)
				require.NoError(t, err)
				assert.True(t, created)
			}
		})
	}
}

func TestSavedContactPromote(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	const email = "dana@example.com"
	id, err := f.Store.EnsureParticipantContext(ctx, email, "Dana", "example.com")
	require.NoError(t, err)
	owner := curatedContact(f, store.ContactAddressEmail, email, nil)
	name := "New Name"
	p, created, err := f.Store.CreatePersonFromParticipantWithDisplayNameContext(ctx, id, &name)
	require.NoError(t, err)
	assert.False(t, created)
	assert.Equal(t, owner, p.ID)
	require.NotNil(t, p.DisplayName)
	assert.Equal(t, "Existing Example", *p.DisplayName)
	assertSavedOwner(t, f.Store, id, owner)
}

func TestSavedContactEmail(t *testing.T) {
	f := storetest.New(t)
	st := f.Store
	ctx := t.Context()
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Dana Kim"})
	require.NoError(t, err)
	const email = "DANA@example.com"
	point, err := st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressEmail, OriginalValue: strings.ToLower(email), Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceEnrichment}})
	require.NoError(t, err)
	batch, err := st.EnsureParticipantsBatch(ctx, []mime.Address{{Email: email, Domain: "example.com"}})
	require.NoError(t, err)
	require.NoError(t, st.CompleteSyncAndUpdateSourceCursorContext(ctx, f.StartSync(), f.Source.ID, "cursor"))
	assertSavedOwner(t, st, batch[email], p.ID)
	person, err := st.GetPersonContext(ctx, p.ID)
	require.NoError(t, err)
	_, err = st.ApplyPersonProfilePatchContext(ctx, p.ID, person.Revision, store.PersonProfilePatch{
		ContactPoints: &store.PersonContactPointPatch{Supersede: []int64{point.Envelope.ID}},
	})
	require.NoError(t, err)
	owner, err := st.PersonForParticipantsContext(ctx, []int64{batch[email]})
	require.NoError(t, err)
	assert.Nil(t, owner)
}

func TestSavedContactRetryAndUnrelatedUnlink(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	id := f.EnsureParticipant("first@example.com", "Dana", "example.com")
	person, _, err := st.CreatePersonFromParticipantWithDisplayNameContext(ctx, id, nil)
	require.NoError(t, err)
	_, err = st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressEmail, OriginalValue: "second@example.com", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	second := f.EnsureParticipant("second@example.com", "Dana", "example.com")
	// Force the first attach to fail after sync has committed.
	_, err = st.DB().ExecContext(ctx, "ALTER TABLE person_participants RENAME COLUMN match_owned TO unavailable")
	require.NoError(t, err)
	require.NoError(t, st.CompleteSync(f.StartSync(), ""))
	owner, err := st.PersonForParticipantsContext(ctx, []int64{second})
	require.NoError(t, err)
	assert.Nil(t, owner)
	_, err = st.DB().ExecContext(ctx, "ALTER TABLE person_participants RENAME COLUMN unavailable TO match_owned")
	require.NoError(t, err)
	require.NoError(t, st.CompleteSync(f.StartSync(), ""))
	assertSavedOwner(t, st, second, person.ID)
	left := f.EnsureParticipant("left@example.com", "Left", "example.com")
	right := f.EnsureParticipant("right@example.com", "Right", "example.com")
	candidate := upsertPairCandidate(t, st, left, right)
	_, _, err = st.AcceptIdentityMatchCandidateContext(ctx, candidate.ID, "system", new("stable provider ID"))
	require.NoError(t, err)
	_, err = st.DecideIdentityMatchCandidateContext(ctx, candidate.ID, store.IdentityMatchStateRejected, "user", new("different people"))
	require.NoError(t, err)
	assertSavedOwner(t, st, second, person.ID)
}

func TestSavedContactOwnershipChanges(t *testing.T) {
	for _, change := range []string{"reject", "remove", "linked before sync"} {
		t.Run(change, func(t *testing.T) {
			f := storetest.New(t)
			st, ctx := f.Store, t.Context()
			const phone = "+12025550143"
			p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Dana", Phones: []store.PersonCreateContact{{Value: phone}}})
			require.NoError(t, err)
			id, err := st.EnsureParticipantByPhone(ctx, phone, "Dana", "imessage")
			require.NoError(t, err)
			email := f.EnsureParticipant("dana@example.com", "Dana", "example.com")
			if change != "linked before sync" {
				require.NoError(t, st.CompleteSync(f.StartSync(), ""))
				assertSavedOwner(t, st, id, p.ID)
			}
			unbound := func(id int64) {
				t.Helper()
				owner, err := st.PersonForParticipantsContext(ctx, []int64{id})
				require.NoError(t, err)
				assert.Nil(t, owner)
			}
			candidate := upsertPairCandidate(t, st, id, email)
			_, _, err = st.AcceptIdentityMatchCandidateContext(ctx, candidate.ID, "system", new("stable provider ID"))
			require.NoError(t, err)
			if change == "linked before sync" {
				require.NoError(t, st.CompleteSync(f.StartSync(), ""))
			}
			assertSavedOwner(t, st, id, p.ID)
			assertSavedOwner(t, st, email, p.ID)
			switch change {
			case "reject":
				_, err = st.DecideIdentityMatchCandidateContext(ctx, candidate.ID, store.IdentityMatchStateRejected, "user", new("different people"))
				require.NoError(t, err)
				assertSavedOwner(t, st, id, p.ID)
				unbound(email)
			case "remove":
				profile, err := st.GetPersonProfileContext(ctx, p.ID)
				require.NoError(t, err)
				require.Len(t, profile.ContactPoints, 1)
				require.NoError(t, st.SupersedePersonContactPointContext(ctx, p.ID, profile.ContactPoints[0].Envelope.ID, nil))
				unbound(id)
				unbound(email)
			}
		})
	}
}

func TestSavedContactIdentifierSurvivesUnrelatedEdit(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	const email = "dana@example.com"
	owner := curatedContact(f, store.ContactAddressEmail, email, nil)
	id, err := st.EnsureParticipantByIdentifierContext(ctx, "imessage", strings.ToUpper(email), "Dana")
	require.NoError(t, err)
	// Twilio and Bland complete their runs without replacing the cursor.
	require.NoError(t, st.CompleteSyncAndPreserveSourceCursorContext(ctx, f.StartSync(), f.Source.ID, ""))
	assertSavedOwner(t, st, id, owner)

	other := curatedContact(f, store.ContactAddressEmail, email, nil)
	point, err := st.AddPersonContactPointContext(ctx, other, store.PersonContactPointInput{
		AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550143", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, other, point.Envelope.ID, nil))
	assertSavedOwner(t, st, id, owner)
}

func TestSavedContactObservation(t *testing.T) {
	for _, action := range []string{"sync", "promote", "conflict"} {
		t.Run(action, func(t *testing.T) {
			f := storetest.New(t)
			st, ctx := f.Store, t.Context()
			const phone = "+12025550143"
			owner := curatedContact(f, store.ContactAddressPhone, phone, nil)
			id := f.EnsureParticipant("primary@example.com", "Dana", "example.com")
			_, err := st.RecordContactObservationContext(ctx, id, store.ParticipantContactObservationInput{
				AddressKind: store.ContactAddressPhone, OriginalValue: phone,
				Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation},
			})
			require.NoError(t, err)
			switch action {
			case "promote":
				p, created, err := st.CreatePersonFromParticipantWithDisplayNameContext(ctx, id, nil)
				require.NoError(t, err)
				assert.False(t, created)
				assert.Equal(t, owner, p.ID)
			case "conflict":
				curatedContact(f, store.ContactAddressEmail, "primary@example.com", nil)
				require.NoError(t, st.CompleteSync(f.StartSync(), ""))
				p, err := st.PersonForParticipantsContext(ctx, []int64{id})
				require.NoError(t, err)
				assert.Nil(t, p)
			case "sync":
				require.NoError(t, st.CompleteSync(f.StartSync(), ""))
				assertSavedOwner(t, st, id, owner)
			}
		})
	}
}

func TestSavedContactKeepsFormattedPhone(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	owner := curatedContact(f, store.ContactAddressPhone, "+12025550143", nil)
	email, err := st.AddPersonContactPointContext(ctx, owner, store.PersonContactPointInput{
		AddressKind: store.ContactAddressEmail, OriginalValue: "primary@example.org", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	telegramObservedPhone(f, "+1 202 555 0143")
	id := f.EnsureParticipant("primary@example.org", "Existing Example", "example.org")
	require.NoError(t, st.CompleteSync(f.StartSync(), ""))
	assertSavedOwner(t, st, id, owner)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, owner, email.Envelope.ID, nil))
	assertSavedOwner(t, st, id, owner)
}

func TestSavedContactAttachedConflict(t *testing.T) {
	for _, kind := range []store.ContactAddressKind{store.ContactAddressEmail, store.ContactAddressPhone} {
		t.Run(string(kind), func(t *testing.T) {
			f := storetest.New(t)
			st, ctx := f.Store, t.Context()
			value := "dana@example.com"
			if kind == store.ContactAddressPhone {
				value = "+12025550143"
			}
			var held, sender int64
			var err error
			if kind == store.ContactAddressEmail {
				held = f.EnsureParticipant(value, "Dana", "example.com")
			} else {
				held, err = st.EnsureParticipantByPhone(ctx, "+1 (202) 555-0143", "Sam", "imessage")
				require.NoError(t, err)
			}
			_, _, err = st.CreatePersonFromParticipantWithDisplayNameContext(ctx, held, nil)
			require.NoError(t, err)
			curatedContact(f, kind, value, nil)
			if kind == store.ContactAddressEmail {
				sender, err = st.EnsureParticipantByIdentifierContext(ctx, "imessage", strings.ToUpper(value), "Dana")
			} else {
				sender, err = st.EnsurePhoneParticipantContext(ctx, value, "Dana")
			}
			require.NoError(t, err)
			require.NotEqual(t, held, sender)
			require.NoError(t, st.CompleteSync(f.StartSync(), ""))
			owner, err := st.PersonForParticipantsContext(ctx, []int64{sender})
			require.NoError(t, err)
			assert.Nil(t, owner)
		})
	}
}

func TestSavedContactFormattedObservationOnly(t *testing.T) {
	f := storetest.New(t)
	owner := curatedContact(f, store.ContactAddressPhone, "+12025550143", nil)
	telegramObservedPhone(f, "+1 202 555 0143")
	id := f.EnsureParticipant("primary@example.org", "Existing Example", "example.org")
	require.NoError(t, f.Store.CompleteSync(f.StartSync(), ""))
	assertSavedOwner(t, f.Store, id, owner)
}

func TestSavedContactAutomaticLink(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	owner := curatedContact(f, store.ContactAddressPhone, "+12025550143", nil)
	curatedContact(f, store.ContactAddressEmail, "other@example.org", nil)
	id, err := st.EnsureParticipantByPhone(ctx, "+12025550143", "Dana", "imessage")
	require.NoError(t, err)
	require.NoError(t, st.CompleteSync(f.StartSync(), ""))
	email := f.EnsureParticipant("other@example.org", "Other", "example.org")
	candidate := upsertPairCandidate(t, st, id, email)
	_, _, err = st.AcceptIdentityMatchCandidateContext(ctx, candidate.ID, "system", new("stable provider ID"))
	require.NoError(t, err)
	require.NoError(t, st.CompleteSync(f.StartSync(), ""))
	assertSavedOwner(t, st, id, owner)
	assertSavedOwner(t, st, email, owner)
}

func TestSavedContactRoomEvidence(t *testing.T) {
	for _, scenario := range []string{"cold", "unverified"} {
		t.Run(scenario, func(t *testing.T) {
			st, source, room := policyObservationFixture(t)
			ctx := t.Context()
			const email = "member@example.org"
			_, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Dana", Emails: []store.PersonCreateContact{{Value: email}}})
			require.NoError(t, err)
			input := store.ConversationParticipantIdentity{IdentifierType: "beeper", IdentifierValue: "member", Email: email}
			if scenario == "unverified" {
				_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE sources SET source_type='teams' WHERE id=?"), source)
				require.NoError(t, err)
				input.IdentifierType, input.Email, input.UnverifiedEmail = "teams", "", email
			}
			member, err := st.ResolveConversationParticipantContext(ctx, room, input)
			require.NoError(t, err)
			if scenario == "cold" {
				require.NoError(t, st.SetConversationPolicyOverride(ctx, source, "full", conversationpolicy.Cold))
			}
			evidence, err := st.ListParticipantObservationsContext(ctx, member.ParticipantID, true)
			require.NoError(t, err)
			require.Contains(t, observationEmails(evidence), email)
			st.AttachSavedContacts(ctx)
			p, err := st.PersonForParticipantsContext(ctx, []int64{member.ParticipantID})
			require.NoError(t, err)
			assert.Nil(t, p)
		})
	}
}

func observationEmails(observations []store.ParticipantContactObservation) []string {
	var emails []string
	for _, observation := range observations {
		if observation.AddressKind == store.ContactAddressEmail {
			emails = append(emails, observation.NormalizedValue)
		}
	}
	return emails
}

func TestSavedContactLocalPhone(t *testing.T) {
	f := storetest.New(t)
	owner := curatedContact(f, store.ContactAddressPhone, "+12025550143", nil)
	telegramObservedPhone(f, "(202) 555-0143")
	id := f.EnsureParticipant("primary@example.org", "Existing Example", "example.org")
	require.NoError(t, f.Store.CompleteSync(f.StartSync(), ""))
	assertSavedOwner(t, f.Store, id, owner)
}

func TestSavedContactOtherPersonEdit(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	owner := curatedContact(f, store.ContactAddressPhone, "+12025550143", nil)
	other := curatedContact(f, store.ContactAddressEmail, "bob@example.org", nil)
	id := f.EnsureParticipant("primary@example.org", "Dana", "example.org")
	obs, err := st.RecordContactObservationContext(ctx, id, store.ParticipantContactObservationInput{
		AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550143",
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation},
	})
	require.NoError(t, err)
	require.NoError(t, st.CompleteSync(f.StartSync(), ""))
	assertSavedOwner(t, st, id, owner)
	require.NoError(t, st.SupersedeParticipantObservationContext(ctx, id, obs.Observation.Envelope.ID, nil))
	assertSavedOwner(t, st, id, owner)
	profile, err := st.GetPersonProfileContext(ctx, other)
	require.NoError(t, err)
	require.Len(t, profile.ContactPoints, 1)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, other, profile.ContactPoints[0].Envelope.ID, nil))
	assertSavedOwner(t, st, id, owner)
	left := f.EnsureParticipant("left@example.com", "Left", "example.com")
	right := f.EnsureParticipant("right@example.com", "Right", "example.com")
	candidate := upsertPairCandidate(t, st, left, right)
	_, _, err = st.AcceptIdentityMatchCandidateContext(ctx, candidate.ID, "system", new("stable provider ID"))
	require.NoError(t, err)
	_, err = st.DecideIdentityMatchCandidateContext(ctx, candidate.ID, store.IdentityMatchStateRejected, "user", new("different people"))
	require.NoError(t, err)
	assertSavedOwner(t, st, id, owner)
}

func TestSaveParticipantTimeline(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	owner := f.EnsureParticipant("owner@example.test", "Owner", "example.test")
	sender := f.EnsureParticipant("avery@example.test", "Avery", "example.test")
	require.NoError(t, f.Store.AddAccountIdentity(f.Source.ID, "owner@example.test", "manual"))
	at := time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)
	msg := f.NewMessage().WithSentAt(at).Build()
	msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
	id, err := f.Store.UpsertMessage(msg)
	require.NoError(t, err)
	require.NoError(t, f.Store.ReplaceMessageRecipients(id, "from", []int64{sender}, nil))
	require.NoError(t, f.Store.ReplaceMessageRecipients(id, "to", []int64{owner}, nil))
	projector, err := activity.NewProjector(activityrepo.New(f.Store), activity.Options{Timezone: "UTC"})
	require.NoError(t, err)
	_, err = projector.RunOnce(ctx)
	require.NoError(t, err)

	person, created, err := f.Store.CreatePersonFromParticipant(sender)
	require.NoError(t, err)
	require.True(t, created)
	result, err := timeline.Build(ctx, timeline.Sources{Store: f.Store}, timeline.Request{
		With: fmt.Sprintf("person:%d", person.ID), Scope: timeline.Scope{Owner: true},
	})
	require.NoError(t, err)
	assert.Len(t, result.History, 1)
	state, err := f.Store.ContactStateContext(ctx, person.ID, at)
	require.NoError(t, err)
	assert.Equal(t, int64(1), state.InteractionCount)
	assert.Equal(t, fmt.Sprintf("message:%d", id), state.LastInboundRef)
}

// A confirmed link that gives a saved person another address must show that
// address's history at once, without waiting for the activity projector.
func TestLinkParticipantTimeline(t *testing.T) {
	for _, action := range []string{"new link", "link again", "accept indirect match"} {
		t.Run(action, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			st, account, book := storetest.NewCardDAVStore(t)
			ctx := t.Context()
			ensure := func(email string) int64 {
				id, err := st.EnsureParticipant(email, "Avery", "example.test")
				require.NoError(err)
				return id
			}
			owner := ensure("owner@example.test")
			a := ensure("avery@example.test")
			b := ensure("avery2@example.test")
			c := ensure("avery3@example.test")
			source, err := st.GetOrCreateSource("gmail", "owner@example.test")
			require.NoError(err)
			require.NoError(st.AddAccountIdentity(source.ID, "owner@example.test", "manual"))
			conversation, err := st.EnsureConversation(ctx, source.ID, "thread", "Thread")
			require.NoError(err)
			at := time.Date(2026, 10, 22, 14, 0, 0, 0, time.UTC)
			message, err := st.UpsertMessage(&store.Message{
				SourceID: source.ID, ConversationID: conversation, SourceMessageID: "message",
				MessageType: "email", SenderID: sql.NullInt64{Int64: b, Valid: true},
				SentAt: sql.NullTime{Time: at, Valid: true},
			})
			require.NoError(err)
			require.NoError(st.ReplaceMessageRecipients(message, "from", []int64{b}, nil))
			require.NoError(st.ReplaceMessageRecipients(message, "to", []int64{owner}, nil))
			projector, err := activity.NewProjector(activityrepo.New(st), activity.Options{Timezone: "UTC"})
			require.NoError(err)
			_, err = projector.RunOnce(ctx)
			require.NoError(err)
			person, _, err := st.CreatePersonFromParticipant(a)
			require.NoError(err)
			history := func() int {
				result, err := timeline.Build(ctx, timeline.Sources{Store: st}, timeline.Request{
					With: fmt.Sprintf("person:%d", person.ID), Scope: timeline.Scope{Owner: true},
				})
				require.NoError(err)
				return len(result.History)
			}
			accept := func(left, right int64, value, actor string) {
				candidate, _, err := st.UpsertIdentityMatchCandidateContext(ctx, store.IdentityMatchCandidateInput{
					LeftKind: store.IdentityMatchParticipant, LeftID: left,
					RightKind: store.IdentityMatchParticipant, RightID: right,
					Basis: store.IdentityMatchStableProviderID, NormalizedValue: &value,
					State: store.IdentityMatchStateCandidate, Source: store.ProvenanceArchiveObservation,
				})
				require.NoError(err)
				_, _, err = st.AcceptIdentityMatchCandidateContext(ctx, candidate.ID, actor, nil)
				require.NoError(err)
			}
			if action != "new link" {
				// A card and automatic matches add b and c. Undoing the
				// card bindings removes both and keeps their links.
				card := carddavfixture.RemoteResource(book.CanonicalURL+"avery.vcf", person.VCardUID,
					"Avery", "avery@example.test", "one")
				card.Emails = append(card.Emails, "avery2@example.test", "avery3@example.test")
				card.RemoteBody = []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + person.VCardUID +
					"\r\nFN:Avery\r\nEMAIL:avery@example.test\r\nEMAIL:avery2@example.test\r\n" +
					"EMAIL:avery3@example.test\r\nEND:VCARD\r\n")
				carddavfixture.ApplyParticipantBindingCards(t, st, account, book, card)
				accept(a, b, "ab", "system")
				accept(b, c, "bc", "system")
				_, err = st.ReconcileCardDAVParticipantBindingsContext(ctx,
					store.CardDAVParticipantBindingOptions{Undo: true})
				require.NoError(err)
				_, err = projector.RunOnce(ctx)
				require.NoError(err)
			}
			require.Zero(history())

			switch action {
			case "accept indirect match":
				accept(a, c, "ac", "user")
			default:
				_, err = st.LinkParticipants(a, b)
				require.NoError(err)
			}

			assert.Equal(1, history())
			state, err := st.ContactStateContext(ctx, person.ID, at)
			require.NoError(err)
			assert.Equal(int64(1), state.InteractionCount)
			assert.Equal(fmt.Sprintf("message:%d", message), state.LastInboundRef)
		})
	}
}
