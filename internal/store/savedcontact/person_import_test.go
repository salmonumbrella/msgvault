package savedcontact_test

import (
	"bytes"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/sqltrace"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/vcard"
)

func TestPersonImportDamagedCard(t *testing.T) {
	st := testutil.NewTestStore(t)
	got := importFile(t, st, "vcard", `BEGIN:VCARD
VERSION:3.0
FN:Ada Example
EMAIL:ada@example.com
TEL:555-0100
TEL:+12025550101
NICKNAME:Ace
END:VCARD
BEGIN:VCARD
VERSION:3.0
broken
END:VCARD
BEGIN:VCARD
VERSION:3.0
FN:Ben Example
END:VCARD
`, false)
	assert.Equal(t, store.PersonImportCounts{Created: 2, Skipped: 1}, got.Counts)
	assert.ElementsMatch(t, []store.PersonImportLeftOut{
		{Kind: "nickname", Reason: "unsupported", Count: 1},
		{Kind: "phone", Reason: "value", Count: 1},
	}, got.LeftOut)
	report, err := json.Marshal(got)
	require.NoError(t, err)
	for _, value := range []string{"555-0100", "Ace", "broken"} {
		assert.NotContains(t, string(report), value)
	}
	require.Len(t, got.Entries, 1)
	assert.Equal(t, 2, got.Entries[0].Ordinal)
	assert.Equal(t, "unreadable", got.Entries[0].Error)
	people, err := st.ListPersonsContext(t.Context())
	require.NoError(t, err)
	require.Len(t, people, 2)
	for _, person := range people {
		if *person.DisplayName == "Ada Example" {
			points, err := st.ListPersonContactPointsContext(t.Context(), person.ID, true)
			require.NoError(t, err)
			require.Len(t, points, 2)
			assert.Equal(t, "+12025550101", points[1].OriginalValue)
		}
	}
}

func personNamed(t *testing.T, st *store.Store, name string) store.Person {
	t.Helper()
	people, err := st.ListPersonsContext(t.Context())
	require.NoError(t, err)
	i := slices.IndexFunc(people, func(p store.Person) bool { return *p.DisplayName == name })
	require.NotEqual(t, -1, i)
	return people[i]
}

func importFile(t *testing.T, st *store.Store, format, data string, preview bool) *store.PersonImport {
	t.Helper()
	in, err := contactfile.Parse(t.Context(), format, strings.NewReader(data))
	require.NoError(t, err)
	got, err := st.ImportPeopleContext(t.Context(), in, preview)
	require.NoError(t, err)
	return got
}

func TestPersonImportPreviewAndDetails(t *testing.T) {
	st := testutil.NewTestStore(t)
	data := "Name,Phone 1 - Value,Organization Title,Labels,Email 1 - Value\nAda,555-0100,Engineer,Friends,ada@example.com\n,,,\n" + strings.Repeat("a", 257) + ",,,\nBen,,,\n"
	preview := importFile(t, st, "google_csv", data, true)
	assert.Zero(t, preview.ID)
	assert.Equal(t, "preview", preview.Status)
	assert.Equal(t, store.PersonImportCounts{Created: 2, Skipped: 1, Failed: 1}, preview.Counts)
	require.Len(t, preview.Entries, 2)
	_, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Ada", Emails: []store.PersonCreateContact{{Value: "ada@example.com"}}})
	require.NoError(t, err)
	r := importFile(t, st, "google_csv", data, false)
	assert.Equal(t, store.PersonImportCounts{Matched: 1, Created: 1, Failed: 1, Skipped: 1}, r.Counts)
	assert.Equal(t, "complete", r.Status)
	require.NotNil(t, r.FinishedAt)
	detail, err := st.GetPersonImportContext(t.Context(), r.ID)
	require.NoError(t, err)
	require.Len(t, detail.Entries, 2)
	assert.Equal(t, preview.LeftOut, detail.LeftOut)
	assert.Len(t, detail.LeftOut, 3)
	assert.Equal(t, "no_name", detail.Entries[0].Error)
	assert.Contains(t, detail.Entries[1].Error, "name")
	list, err := st.ListPersonImportsContext(t.Context())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Empty(t, list[0].Entries)
	t.Run("metadata on repeated points", func(t *testing.T) {
		const card = `BEGIN:VCARD
VERSION:4.0
FN:Bea
EMAIL;TYPE=home:bea@example.com
EMAIL;TYPE=home:bea@example.com
EMAIL;TYPE=work:BEA@example.com
item1.EMAIL:bea@example.com
item1.X-ABLabel:Boat
TEL:tel:+12025550102
TEL;PREF=1:tel:+12025550102
END:VCARD
`
		for _, preview := range []bool{true, false} {
			got := importFile(t, st, "vcard", card, preview)
			assert.Equal(t, 1, got.Counts.Created)
			assert.ElementsMatch(t, []store.PersonImportLeftOut{
				{Kind: "email", Reason: "metadata", Count: 2},
				{Kind: "phone", Reason: "metadata", Count: 1},
			}, got.LeftOut)
		}
	})
	t.Run("unknown detail kind", func(t *testing.T) {
		in := store.PersonImportInput{Format: "vcard", FileName: "contacts.vcf", ContentSHA256: vcard.ContentHash([]byte("synthetic birthday")),
			Entries: []store.PersonImportEntryInput{{Ordinal: 1, Details: []vcard.CardDetail{
				{Kind: vcard.DetailFullName, Value: "Cleo"},
				{Kind: vcard.DetailEmail, Value: "cleo@example.com"},
				{Kind: "birthday", Value: "2000-01-01"},
			}}}}
		want := []store.PersonImportLeftOut{{Kind: "birthday", Reason: vcard.UnreadUnsupported, Count: 1}}
		var saved *store.PersonImport
		for _, preview := range []bool{true, false} {
			saved, err = st.ImportPeopleContext(t.Context(), in, preview)
			require.NoError(t, err)
			assert.Equal(t, 1, saved.Counts.Created)
			assert.Equal(t, want, saved.LeftOut)
		}
		before := personNamed(t, st, "Cleo")
		again, err := st.ImportPeopleContext(t.Context(), in, false)
		require.NoError(t, err)
		assert.Equal(t, 1, again.Counts.Matched)
		assert.Equal(t, want, again.LeftOut)
		after := personNamed(t, st, "Cleo")
		assert.Equal(t, before.Revision, after.Revision)
		assert.Equal(t, directory.PersonETag(before), directory.PersonETag(after))
	})
	t.Run("metadata on saved email", func(t *testing.T) {
		const card = `BEGIN:VCARD
VERSION:4.0
FN:Ada
item1.EMAIL;TYPE=work;PREF=1:ada@example.com
item1.X-ABLabel:Boat
END:VCARD
`
		for _, preview := range []bool{true, false} {
			got := importFile(t, st, "vcard", card, preview)
			assert.Equal(t, 1, got.Counts.Matched)
			assert.Equal(t, []store.PersonImportLeftOut{{Kind: "email", Reason: "metadata", Count: 1}}, got.LeftOut)
		}
	})
}

func TestPersonImportExistingAndNewSenders(t *testing.T) {
	const data = `BEGIN:VCARD
VERSION:4.0
FN:Ada Example
EMAIL:ADA@example.com
EMAIL:ada@example.com
item1.TEL;TYPE=cell,work;PREF=2:tel:+12025550101
item1.X-ABLabel:Boat
item2.ADR;TYPE=home;PREF=1:;;One Street;Example;;;
item2.X-ABLabel:Cabin
ADR:;;Two Street;Example;;;
ORG:Example Labs
TITLE:Engineer
NOTE:Synthetic
END:VCARD
`
	for _, existing := range []bool{true, false} {
		t.Run(strconv.FormatBool(existing), func(t *testing.T) {
			f := storetest.New(t)
			st, ctx := f.Store, t.Context()
			const email = "ada@example.com"
			var id int64
			sender := f.EnsureParticipant(email, "Ada", "example.com")
			msg := f.NewMessage().Build()
			msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
			_, err := st.UpsertMessageContext(ctx, msg)
			require.NoError(t, err)
			var phone int64
			if existing {
				phone, err = st.EnsureParticipantByPhone(ctx, "+12025550101", "Ada", "imessage")
				require.NoError(t, err)
				id = curatedContact(f, store.ContactAddressEmail, email, nil)
			}
			r := importFile(t, st, "vcard", data, false)
			people, err := st.ListPersonsContext(ctx)
			require.NoError(t, err)
			require.Len(t, people, 1)
			p := people[0]
			if existing {
				assert.ElementsMatch(t, []int64{sender, phone}, p.ParticipantIDs)
				assert.Equal(t, 1, r.Counts.Matched)
				assert.Equal(t, []store.PersonImportLeftOut{{Kind: "name", Reason: "kept", Count: 1}}, r.LeftOut)
				assert.Empty(t, r.Entries)
				assert.Equal(t, id, p.ID)
				assert.Equal(t, "Existing Example", *p.DisplayName)
			} else {
				assert.Equal(t, 1, r.Counts.WithHistory)
				require.Len(t, r.Entries, 1)
				assert.Equal(t, "with_history", r.Entries[0].Outcome)
				assert.Equal(t, "Ada Example", r.Entries[0].Name)
				assert.NotEmpty(t, r.Entries[0].PersonUID)
			}
			points, err := st.ListPersonContactPointsContext(ctx, p.ID, true)
			require.NoError(t, err)
			require.Len(t, points, 2)
			for _, point := range points {
				if point.AddressKind == store.ContactAddressPhone {
					assert.Equal(t, store.ProvenanceVCardImport, point.Envelope.Source)
					assert.Equal(t, []string{"cell", "work"}, point.Envelope.TypeTokens)
					assert.Equal(t, new("Boat"), point.Envelope.TypeLabel)
					assert.Equal(t, new(2), point.Envelope.Pref)
					require.NotNil(t, point.Envelope.SourceRef)
					assert.Equal(t, fmt.Sprintf("person-import:%d", r.ID), *point.Envelope.SourceRef)
				}
			}
			again := importFile(t, st, "vcard", data, false)
			assert.Equal(t, 1, again.Counts.Matched)
			assert.Equal(t, r.LeftOut, again.LeftOut)
			updated, err := st.GetPersonContext(ctx, p.ID)
			require.NoError(t, err)
			assert.Equal(t, p.Revision, updated.Revision)
			changed := strings.NewReplacer("Example Labs", "Other Co", "Synthetic", "Different").Replace(data)
			kept := importFile(t, st, "vcard", changed, false)
			assert.Contains(t, kept.LeftOut, store.PersonImportLeftOut{Kind: "job", Reason: "kept", Count: 1})
			assert.Contains(t, kept.LeftOut, store.PersonImportLeftOut{Kind: "note", Reason: "kept", Count: 1})
			jobs, err := st.ListEmploymentsContext(ctx, store.EmploymentFilter{PersonID: p.ID})
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			const csv = `Name,Email 1 - Value,Address 1 - Street,Address 1 - City,Address 1 - Formatted
Ada Example,ada@example.com,One Street,Example,"One Street
Example"
`
			assert.Equal(t, 1, importFile(t, st, "google_csv", csv, false).Counts.Matched)
			profile, err := st.GetPersonProfileContext(ctx, p.ID)
			require.NoError(t, err)

			require.Len(t, profile.Addresses, 2)
			for _, a := range profile.Addresses {
				if a.OriginalValue == "One Street, Example" {
					assert.Equal(t, []string{"home"}, a.Envelope.TypeTokens)
					assert.Equal(t, new("Cabin"), a.Envelope.TypeLabel)
					assert.Equal(t, new(1), a.Envelope.Pref)
				}
			}
			attrs, err := st.ListPersonAttributeValuesContext(ctx, p.ID, store.PersonAttributeQuery{})
			require.NoError(t, err)
			require.Len(t, attrs, 1)
			require.NotNil(t, attrs[0].SourceRef)
			assert.Equal(t, fmt.Sprintf("person-import:%d", r.ID), *attrs[0].SourceRef)
		})
	}
}

func TestPersonImportUpgradeFrom91(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	_, err := f.Store.DB().ExecContext(ctx, "ALTER TABLE person_imports DROP COLUMN message_id")
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, "UPDATE archive_metadata SET value='91' WHERE key='schema_version'")
	require.NoError(t, err)
	require.Error(t, f.Store.ValidateSchemaContext(ctx))
	require.NoError(t, f.Store.InitSchemaUnlessCurrentContext(ctx))
	require.NoError(t, f.Store.ValidateSchemaContext(ctx))

	const card = "BEGIN:VCARD\nVERSION:3.0\nFN:Ada Example\nEND:VCARD\n"
	assert.Equal(t, 1, importFile(t, f.Store, "vcard", card, true).Counts.Created)
	saved := importFile(t, f.Store, "vcard", card, false)
	assert.Equal(t, 1, saved.Counts.Created)
	reports, err := f.Store.ListPersonImportsContext(ctx)
	require.NoError(t, err)
	require.Len(t, reports, 1)
	assert.Equal(t, saved.ID, reports[0].ID)
}

func TestPersonImportHiddenMessage(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	keep, id := f.CreateMessage("keep"), f.CreateMessage("copy")
	const card = "BEGIN:VCARD\nVERSION:3.0\nFN:Ada Example\nEMAIL:ada@example.com\nEND:VCARD\n"
	importFile(t, f.Store, "vcard", card, false)
	const cards = card + "BEGIN:VCARD\nVERSION:3.0\nFN:Ben Example\nEND:VCARD\n"
	in, err := contactfile.Parse(ctx, "vcard", strings.NewReader(cards))
	require.NoError(t, err)
	in.FileName, in.MessageID = "team.vcf", &id
	for _, msg := range []int64{keep, id} {
		require.NoError(t, f.Store.UpsertAttachment(ctx, msg, in.FileName, "text/vcard", "", in.ContentSHA256, len(cards)))
	}
	saved, err := f.Store.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	require.Len(t, saved.Entries, 2)
	assert.Equal(t, "matched", saved.Entries[0].Outcome)
	assert.Equal(t, "created", saved.Entries[1].Outcome)
	_, err = f.Store.MergeDuplicates(ctx, keep, []int64{id}, "hide-copy")
	require.NoError(t, err)
	recent, err := f.Store.ListPersonImportsContext(ctx)
	require.NoError(t, err)
	require.Len(t, recent, 2)
	require.Equal(t, saved.ID, recent[0].ID)
	assert.Nil(t, recent[0].MessageID)
	report, err := f.Store.GetPersonImportContext(ctx, saved.ID)
	require.NoError(t, err)
	assert.Nil(t, report.MessageID)
	assert.Equal(t, saved.Entries, report.Entries)
}

func TestPersonImportMessageLink(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	id := f.CreateMessage("contact-card")
	const card = "BEGIN:VCARD\nVERSION:3.0\nFN:Ada Example\nEND:VCARD\n"
	in, err := contactfile.Parse(ctx, "vcard", strings.NewReader(card))
	require.NoError(t, err)
	in.FileName, in.MessageID = "ada.vcf", &id
	attach := func() {
		require.NoError(t, f.Store.UpsertAttachment(ctx, id, in.FileName, "text/vcard", "", in.ContentSHA256, len(card)))
	}
	attach()
	saved, err := f.Store.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("DELETE FROM attachments WHERE message_id=?"), id)
	require.NoError(t, err)
	attach()
	reports, err := f.Store.ListPersonImportsContext(ctx)
	require.NoError(t, err)
	require.Len(t, reports, 1)
	assert.Equal(t, &id, reports[0].MessageID)
	assert.Empty(t, reports[0].Entries)
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("DELETE FROM messages WHERE id=?"), id)
	require.NoError(t, err)
	report, err := f.Store.GetPersonImportContext(ctx, saved.ID)
	require.NoError(t, err)
	assert.Nil(t, report.MessageID)
	assert.Equal(t, in.FileName, report.FileName)
	assert.Equal(t, 1, report.Counts.Created)
}

// A message's report names people, so a match is listed as the person saved,
// not as the card spells them.
func TestPersonImportMessageMatchName(t *testing.T) {
	f := storetest.New(t)
	ctx := t.Context()
	id := f.CreateMessage("contact-card")
	person, err := f.Store.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Ada Example", Emails: []store.PersonCreateContact{{Value: "ada@example.com"}}})
	require.NoError(t, err)
	in, err := contactfile.Parse(ctx, "vcard", strings.NewReader("BEGIN:VCARD\nVERSION:3.0\nFN:Ada at Work\nEMAIL:ada@example.com\nEND:VCARD\n"))
	require.NoError(t, err)
	in.FileName, in.MessageID = "ada.vcf", &id
	in.Receipt = "message-match"
	var report *store.PersonImport
	for _, preview := range []bool{true, false} {
		report, err = f.Store.ImportPeopleContext(ctx, in, preview)
		require.NoError(t, err)
		require.Len(t, report.Entries, 1)
		assert.Equal(t, "matched", report.Entries[0].Outcome)
		assert.Equal(t, "Ada Example", report.Entries[0].Name, "preview %t", preview)
	}
	person, err = f.Store.GetPersonContext(ctx, person.ID)
	require.NoError(t, err)
	_, err = f.Store.UpdatePersonDisplayNameContext(ctx, person.ID, person.Revision, new("Ada Renamed"))
	require.NoError(t, err)
	replayed, err := f.Store.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	assert.Equal(t, report, replayed)
}

func TestPersonImportMultipleOwners(t *testing.T) {
	f := storetest.New(t)
	const shared = "family@example.com"
	a := curatedContact(f, store.ContactAddressEmail, shared, nil)
	b := curatedContact(f, store.ContactAddressEmail, shared, nil)
	const profile = "https://www.linkedin.com/in/family-example"
	data := "First Name,Last Name,URL,Email Address\nFamily,Example," + profile + "," + shared + "\n"
	preview := importFile(t, f.Store, "linkedin_csv", data, true)
	assert.Equal(t, 1, preview.Counts.Review)
	require.Len(t, preview.Entries, 1)
	assert.Empty(t, preview.Entries[0].PersonUID)
	people, err := f.Store.ListPersonsContext(t.Context())
	require.NoError(t, err)
	assert.Len(t, people, 2)
	pending, err := f.Store.ListIdentityMatchCandidatesContext(t.Context(), []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, pending)
	pid, _, err := f.Store.ParticipantByIdentifierContext(t.Context(), "linkedin", profile)
	require.NoError(t, err)
	assert.Zero(t, pid)
	imports, err := f.Store.ListPersonImportsContext(t.Context())
	require.NoError(t, err)
	assert.Empty(t, imports)
	r := importFile(t, f.Store, "linkedin_csv", data, false)
	require.Len(t, r.Entries, 1)

	person, err := f.Store.GetPersonByUIDContext(t.Context(), r.Entries[0].PersonUID)
	require.NoError(t, err)
	candidates, err := f.Store.ListIdentityMatchCandidatesContext(t.Context(), []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
	require.NoError(t, err)
	require.Len(t, candidates, 2)
	var owners []int64
	for _, c := range candidates {
		assert.Equal(t, store.IdentityMatchPerson, c.LeftKind)
		assert.Equal(t, person.ID, c.RightID)
		assert.Equal(t, store.IdentityMatchEmail, c.Basis)
		owners = append(owners, c.LeftID)
	}
	assert.ElementsMatch(t, []int64{a, b}, owners)
	assert.Equal(t, 1, importFile(t, f.Store, "linkedin_csv", data, false).Counts.Matched)
	t.Run("rejected pairs on retry", func(t *testing.T) {
		ctx, st := t.Context(), f.Store
		for _, c := range candidates {
			_, err := st.DecideIdentityMatchCandidateContext(ctx, c.ID, store.IdentityMatchStateRejected, "user", nil)
			require.NoError(t, err)
		}
		points, err := st.ListPersonContactPointsContext(ctx, person.ID, true)
		require.NoError(t, err)
		require.Len(t, points, 1)
		require.NoError(t, st.SupersedePersonContactPointContext(ctx, person.ID, points[0].Envelope.ID, nil))
		assert.Equal(t, store.PersonImportCounts{Matched: 1}, importFile(t, st, "linkedin_csv", data, false).Counts)
		pending, err := st.ListIdentityMatchCandidatesContext(ctx, []store.IdentityMatchState{store.IdentityMatchStateCandidate, store.IdentityMatchStateConflict}, 10, 0)
		require.NoError(t, err)
		assert.Empty(t, pending)
		points, err = st.ListPersonContactPointsContext(ctx, person.ID, true)
		require.NoError(t, err)
		assert.Empty(t, points)
	})
}

func TestPersonImportLinkedInAndLaterChat(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	const url = "https://www.linkedin.com/in/ada-example"
	pid, err := st.EnsureParticipantByIdentifierContext(ctx, "linkedin", url, "Ada")
	require.NoError(t, err)
	r := importFile(t, st, "linkedin_csv", "First Name,Last Name,URL,Email Address\nAda,Example,"+url+"\nBen,Example,https://www.linkedin.com/in/ben-example\n", false)
	assert.Equal(t, 2, r.Counts.Created)
	people, err := st.ListPersonsContext(ctx)
	require.NoError(t, err)
	require.Len(t, people, 2)
	for _, p := range people {
		require.Len(t, p.ParticipantIDs, 1)
		if *p.DisplayName == "Ada Example" {
			assert.Equal(t, pid, p.ParticipantIDs[0])
		}
	}
	r = importFile(t, st, "google_csv", "Name,Phone 1 - Value\nAda Example,+12025550123\n", false)
	assert.Equal(t, 1, r.Counts.Created)
	chat, err := st.EnsureParticipantByPhone(ctx, "+12025550123", "Ada", "imessage")
	require.NoError(t, err)
	st.AttachSavedContacts(ctx)
	people, err = st.ListPersonsContext(ctx)
	require.NoError(t, err)
	require.Len(t, people, 3)
	var members []int64
	for _, p := range people {
		members = append(members, p.ParticipantIDs...)
	}
	assert.Contains(t, members, chat)
}

func TestPersonImportReplayAfterMerge(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	const data = "BEGIN:VCARD\nVERSION:3.0\nFN:Right\nEND:VCARD\n"
	in, err := contactfile.Parse(ctx, "vcard", strings.NewReader(data))
	require.NoError(t, err)
	in.Receipt = "before-merge"
	first, err := st.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	assert.Equal(t, 1, first.Counts.Created)
	people, err := st.ListPersonsContext(ctx)
	require.NoError(t, err)
	require.Len(t, people, 1)
	right := people[0]
	left := storetest.MustPromotedPerson(ctx, t, st, "left@example.com", "Left")
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: left.ID, AbsorbedID: right.ID, ExpectedSurvivorRevision: left.Revision, ExpectedAbsorbedRevision: right.Revision, IdempotencyKey: "import-pair-merge", Actor: "user"})
	require.NoError(t, err)
	detail, err := st.GetPersonMergeContext(ctx, merged.Merge.ID)
	require.NoError(t, err)
	assert.Equal(t, "user", detail.Merge.Actor)
	replay, err := st.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	assert.Equal(t, first, replay)
	// A new preview of the same bytes follows the retired UID.
	assert.Equal(t, 1, importFile(t, st, "vcard", data, false).Counts.Matched)
}

func TestPersonImportPhoneNumbers(t *testing.T) {
	f := storetest.New(t)
	curatedContact(f, store.ContactAddressPhone, "+12025550100", nil)
	for _, number := range []string{"(202) 555-0100", "1 202 555 0100"} {
		r := importFile(t, f.Store, "google_csv", "Name,Phone 1 - Value\nAda,"+number+"\n", true)
		assert.Equal(t, 1, r.Counts.Matched, number)
		assert.Empty(t, r.Entries)
	}
	for _, number := range []string{"612 345 678", "06 12 34 56 78", "0412 345 678", "+12025550100,99", "+12025550100x99", "tel:+12025550100;ext=99"} {
		r := importFile(t, f.Store, "vcard", "BEGIN:VCARD\nVERSION:4.0\nFN:Ada\nTEL:"+number+"\nEND:VCARD\n", true)
		assert.Equal(t, 1, r.Counts.Created, number)
		assert.Empty(t, r.Entries)
		assert.Equal(t, []store.PersonImportLeftOut{{Kind: "phone", Reason: "value", Count: 1}}, r.LeftOut)
	}
}

func TestPersonImportReexport(t *testing.T) {
	st := testutil.NewTestStore(t)
	const data = `{"friends":[{"name":"Ada"},{"name":"Ben"}]}`
	assert.Equal(t, 2, importFile(t, st, "facebook_json", data, false).Counts.Created)
	assert.Equal(t, 2, importFile(t, st, "facebook_json", data, false).Counts.Matched)
	assert.Equal(t, 3, importFile(t, st, "facebook_json", strings.Replace(data, "]", `,{"name":"Cam"}]`, 1), false).Counts.Created)
	const couple = "Name,Phone 1 - Value,Email 1 - Value\nRobin,+12025550100,robin@example.com\nRobin,+12025550100,taylor@example.com\n"
	assert.Equal(t, store.PersonImportCounts{Created: 1, Review: 1}, importFile(t, st, "google_csv", couple, false).Counts)
	pairs, err := st.ListIdentityMatchCandidatesContext(t.Context(), []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
	require.NoError(t, err)
	assert.Len(t, pairs, 1)
	assert.Equal(t, 2, importFile(t, st, "google_csv", couple+"\n", false).Counts.Matched)
}

func TestPersonImportIgnoresUID(t *testing.T) {
	const data = "BEGIN:VCARD\nVERSION:3.0\nUID:same\nFN:First\nEMAIL:one@example.com\nEND:VCARD\n"
	st := testutil.NewTestStore(t)
	assert.Equal(t, 1, importFile(t, st, "vcard", data, false).Counts.Created)
	other := strings.NewReplacer("one@", "two@", "First", "Second").Replace(data)
	assert.Equal(t, 1, importFile(t, st, "vcard", other, false).Counts.Created)
}

func TestPersonImportMovedAddress(t *testing.T) {
	f := storetest.New(t)
	st, ctx := f.Store, t.Context()
	const email = "moved@example.com"
	const data = "Name,Email 1 - Value\nAda," + email + "\n"
	id := curatedContact(f, store.ContactAddressEmail, email, nil)
	assert.Equal(t, 1, importFile(t, st, "google_csv", data, false).Counts.Matched)
	points, err := st.ListPersonContactPointsContext(ctx, id, true)
	require.NoError(t, err)
	require.Len(t, points, 1)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, id, points[0].Envelope.ID, nil))
	curatedContact(f, store.ContactAddressEmail, email, nil)
	assert.Equal(t, 1, importFile(t, st, "google_csv", data, false).Counts.Review)
	people, err := st.ListPersonsContext(ctx)
	require.NoError(t, err)
	assert.Len(t, people, 2)
	points, err = st.ListPersonContactPointsContext(ctx, id, true)
	require.NoError(t, err)
	assert.Empty(t, points)
}

func TestPersonImportUnsavedSenders(t *testing.T) {
	for _, tc := range []struct {
		sender   string
		decision store.IdentityMatchState
	}{
		{"linkedin", store.IdentityMatchStateRejected},
		{"linkedin-pre-rejected", store.IdentityMatchStateRejected},
		{"phone", store.IdentityMatchStateAccepted},
	} {
		t.Run(tc.sender+"/"+string(tc.decision), func(t *testing.T) {
			f := storetest.New(t)
			st, ctx := f.Store, t.Context()
			const email = "pair@example.com"
			first := f.EnsureParticipant(email, "Ada", "example.com")
			var second int64
			var err error
			format, data := "google_csv", "Name,Email 1 - Value,Phone 1 - Value\nAda,"+email+",+12025550100\n"
			if tc.sender != "phone" {
				const url = "https://www.linkedin.com/in/pair-example"
				second, err = st.EnsureParticipantByIdentifierContext(ctx, "linkedin", url, "Ada")
				format, data = "linkedin_csv", "First Name,Last Name,URL,Email Address\nAda,Example,"+url+","+email+"\n"
			} else {
				second, err = st.EnsureParticipantByPhone(ctx, "+12025550100", "Ada", "imessage")
			}
			require.NoError(t, err)
			var old *store.IdentityMatchCandidate
			if tc.sender != "phone" {
				old, _, err = st.UpsertIdentityMatchCandidateContext(ctx, store.IdentityMatchCandidateInput{LeftKind: store.IdentityMatchParticipant, LeftID: first, RightKind: store.IdentityMatchParticipant, RightID: second, Basis: store.IdentityMatchEmail, NormalizedValue: new(email), State: store.IdentityMatchStateCandidate, Source: store.ProvenanceArchiveObservation})
				require.NoError(t, err)
			}
			if tc.sender == "linkedin-pre-rejected" {
				t.Run("already rejected", func(t *testing.T) {
					_, err := st.DecideIdentityMatchCandidateContext(ctx, old.ID, store.IdentityMatchStateRejected, "user", nil)
					require.NoError(t, err)
					r := importFile(t, st, format, data, false)
					assert.Equal(t, store.PersonImportCounts{Created: 1}, r.Counts)
					assert.Contains(t, r.LeftOut, store.PersonImportLeftOut{Kind: "social profile", Reason: "ambiguous", Count: 1})
					pending, err := st.ListIdentityMatchReviewsContext(ctx, []store.IdentityMatchState{store.IdentityMatchStateCandidate, store.IdentityMatchStateConflict}, 10, 0)
					require.NoError(t, err)
					assert.Empty(t, pending)
					st.AttachSavedContacts(ctx)
					people, err := st.ListPersonsContext(ctx)
					require.NoError(t, err)
					require.Len(t, people, 1)
					assert.Empty(t, people[0].ParticipantIDs)
				})
				return
			}
			r := importFile(t, st, format, data, false)
			assert.Equal(t, 1, r.Counts.Review)
			members := func() []int64 {
				st.AttachSavedContacts(ctx)
				people, err := st.ListPersonsContext(ctx)
				require.NoError(t, err)
				require.Len(t, people, 1)
				return people[0].ParticipantIDs
			}
			t.Run("held sender queries", func(t *testing.T) {
				var logs bytes.Buffer
				previous := slog.Default()
				sqltrace.Configure(sqltrace.Options{FullTrace: true})
				slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
				defer func() {
					slog.SetDefault(previous)
					sqltrace.Configure(sqltrace.Options{})
				}()
				st.AttachSavedContacts(ctx)
				require.Positive(t, strings.Count(logs.String(), "stmt="))
				assert.Zero(t, strings.Count(logs.String(), "SELECT kind, value, CAST(NULL AS TEXT)"))
			})
			assert.Empty(t, members())
			pairs, err := st.ListIdentityMatchReviewsContext(ctx, []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
			require.NoError(t, err)
			require.Len(t, pairs, 1)
			if old != nil {
				assert.Equal(t, old.ID, pairs[0].ID)
			}
			assert.Equal(t, store.IdentityMatchParticipant, pairs[0].LeftKind)
			assert.Equal(t, store.IdentityMatchParticipant, pairs[0].RightKind)
			_, _, err = st.DecideIdentityMatchReviewedContext(ctx, pairs[0].ID, pairs[0].ReviewToken, tc.decision, nil)
			require.NoError(t, err)
			if tc.decision == store.IdentityMatchStateAccepted {
				assert.ElementsMatch(t, []int64{first, second}, members())
			} else {
				assert.Empty(t, members())
			}
		})
	}
}

func TestPersonImportSharedContacts(t *testing.T) {
	t.Run("same name and email with different profiles", func(t *testing.T) {
		st := testutil.NewTestStore(t)
		const data = `First Name,Last Name,URL,Email Address
Alex,Example,https://www.linkedin.com/in/alex-one,alex@example.com
Alex,Example,https://www.linkedin.com/in/alex-two,alex@example.com
`
		r := importFile(t, st, "linkedin_csv", data, false)
		assert.Equal(t, store.PersonImportCounts{Created: 1, Review: 1}, r.Counts)
		pairs, err := st.ListIdentityMatchCandidatesContext(t.Context(), []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
		require.NoError(t, err)
		assert.Len(t, pairs, 1)
	})
	const header = "Name,Phone 1 - Value,Email 1 - Value,Email 2 - Value\n"
	for _, tc := range []struct {
		name, rows string
		saved      bool
		counts     store.PersonImportCounts
		pairs      int
	}{
		{"saved owner last", "Sam,+12025550100,,\nRobin,+12025550100,robin@example.com,\n", true, store.PersonImportCounts{Created: 1, Matched: 1}, 0},
		{"two owners", "Ada,,a@example.com,\nBen,,b@example.com,\nBoth,,a@example.com,b@example.com\n", false, store.PersonImportCounts{Created: 2, Review: 1}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			if tc.saved {
				_, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Robin", Emails: []store.PersonCreateContact{{Value: "robin@example.com"}}})
				require.NoError(t, err)
			}
			r := importFile(t, st, "google_csv", header+tc.rows, false)
			assert.Equal(t, tc.counts, r.Counts)
			pairs, err := st.ListIdentityMatchCandidatesContext(t.Context(), []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
			require.NoError(t, err)
			assert.Len(t, pairs, tc.pairs)
		})
	}
}
