package savedcontact_test

import (
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonImportDamagedCardAndRetry(t *testing.T) {
	st := testutil.NewTestStore(t)
	input, err := contactfile.Parse(t.Context(), "vcard", strings.NewReader(`BEGIN:VCARD
VERSION:3.0
FN:Ada Example
EMAIL:ada@example.com
NICKNAME:Ace
URL:https://example.com/ada
IMPP:xmpp:chat@example.com
CATEGORIES:Friends\, close,Team
item1.X-ABDATE:2001-02-03
item1.X-ABLabel:Graduation
END:VCARD
BEGIN:VCARD
VERSION:3.0
broken
BEGIN:VCARD
VERSION:3.0
FN:Ben Example
END:VCARD
`))
	require.NoError(t, err)
	for _, want := range []store.PersonImportCounts{{Created: 2, Skipped: 1}, {Matched: 2, Skipped: 1}} {
		got, err := st.ImportPeopleContext(t.Context(), input, false)
		require.NoError(t, err)
		assert.Equal(t, want, got.Counts)
		assert.Equal(t, map[string]int{
			"NICKNAME": 1, "URL": 1, "IMPP": 1, "CATEGORIES": 2, "X-ABDATE": 1, "X-ABLABEL": 1,
		}, got.Omitted)
		report, err := json.Marshal(got)
		require.NoError(t, err)
		for _, value := range []string{"Ace", "example.com/ada", "chat@example.com", "Friends", "Team", "2001-02-03", "Graduation", "broken"} {
			assert.NotContains(t, string(report), value)
		}
		require.Len(t, got.Entries, 1)
		assert.Equal(t, 2, got.Entries[0].Ordinal)
		assert.Equal(t, "unreadable", got.Entries[0].Error)
	}
	people, err := st.ListPersonsContext(t.Context())
	require.NoError(t, err)
	assert.Len(t, people, 2)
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
	data := "Name,Phone 1 - Value,Organization Title,Labels\nAda,555-0100,Engineer,Friends\n,,,\n" + strings.Repeat("a", 257) + ",,,\nBen,,,\n"
	preview := importFile(t, st, "google_csv", data, true)
	assert.Zero(t, preview.ID)
	assert.Equal(t, "preview", preview.Status)
	assert.Equal(t, store.PersonImportCounts{Created: 2, Skipped: 1, Failed: 1}, preview.Counts)
	require.Len(t, preview.Entries, 3)
	assert.Empty(t, preview.Entries[0].PersonUID)
	people, err := st.ListPersonsContext(t.Context())
	require.NoError(t, err)
	assert.Empty(t, people)
	list, err := st.ListPersonImportsContext(t.Context())
	require.NoError(t, err)
	assert.Empty(t, list)
	r := importFile(t, st, "google_csv", data, false)
	assert.Equal(t, preview.Counts, r.Counts)
	assert.Equal(t, "complete", r.Status)
	require.NotNil(t, r.FinishedAt)
	assert.Equal(t, 1, r.Omitted["labels"])
	detail, err := st.GetPersonImportContext(t.Context(), r.ID)
	require.NoError(t, err)
	require.Len(t, detail.Entries, 3)
	assert.Equal(t, []string{"555-0100"}, detail.Entries[0].Unapplied)
	assert.Equal(t, 1, detail.Omitted["TITLE"])
	assert.Equal(t, preview.Omitted, detail.Omitted)
	assert.Equal(t, "no_name", detail.Entries[1].Error)
	assert.Contains(t, detail.Entries[2].Error, "name")
	list, err = st.ListPersonImportsContext(t.Context())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Empty(t, list[0].Entries)
}

func TestPersonImportExistingAndNewSenders(t *testing.T) {
	const data = `BEGIN:VCARD
VERSION:4.0
FN:Ada Example
EMAIL:ADA@example.com
EMAIL:ada@example.com
TEL:tel:+12025550101
ADR:;;One Street;Example;;;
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
			phone, err := st.EnsureParticipantByPhone(ctx, "+12025550101", "Ada", "imessage")
			require.NoError(t, err)
			if existing {
				preview := importFile(t, st, "vcard", data, true)
				assert.Equal(t, store.PersonImportCounts{WithHistory: 1}, preview.Counts)
				require.Len(t, preview.Entries, 1)
				assert.Equal(t, "Ada Example", preview.Entries[0].Name)
				assert.Empty(t, preview.Entries[0].PersonUID)
				id = curatedContact(f, store.ContactAddressEmail, email, nil)
			}
			r := importFile(t, st, "vcard", data, false)
			people, err := st.ListPersonsContext(ctx)
			require.NoError(t, err)
			require.Len(t, people, 1)
			p := people[0]
			assert.ElementsMatch(t, []int64{sender, phone}, p.ParticipantIDs)
			if existing {
				assert.Equal(t, 1, r.Counts.Matched)
				assert.Equal(t, map[string]int{"ORG": 1, "TITLE": 1, "ADR": 2, "NOTE": 1}, r.Omitted)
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
					require.NotNil(t, point.Envelope.SourceRef)
					assert.Equal(t, fmt.Sprintf("person-import:%d", r.ID), *point.Envelope.SourceRef)
				}
			}
			profile, err := st.GetPersonProfileContext(ctx, p.ID)
			require.NoError(t, err)
			if existing {
				assert.Empty(t, profile.Addresses)
			} else {
				assert.Len(t, profile.Addresses, 2)
				attrs, err := st.ListPersonAttributeValuesContext(ctx, p.ID, store.PersonAttributeQuery{})
				require.NoError(t, err)
				require.Len(t, attrs, 1)
				require.NotNil(t, attrs[0].SourceRef)
				assert.Equal(t, fmt.Sprintf("person-import:%d", r.ID), *attrs[0].SourceRef)
			}
		})
	}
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
	people, err := f.Store.ListPersonsContext(t.Context())
	require.NoError(t, err)
	assert.Len(t, people, 2)
	pending, err := f.Store.ListIdentityMatchCandidatesContext(t.Context(), []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, pending)
	imports, err := f.Store.ListPersonImportsContext(t.Context())
	require.NoError(t, err)
	assert.Empty(t, imports)
	r := importFile(t, f.Store, "linkedin_csv", data, false)
	require.Len(t, r.Entries, 1)
	assert.Equal(t, []string{profile}, r.Entries[0].Unapplied)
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
		_, _, err := f.Store.AcceptIdentityMatchCandidateContext(t.Context(), c.ID, "user", nil)
		require.ErrorIs(t, err, store.ErrPersonBindingConflict)
	}
	assert.ElementsMatch(t, []int64{a, b}, owners)
	assert.Equal(t, 1, importFile(t, f.Store, "linkedin_csv", data, false).Counts.Matched)
}

func TestPersonImportLinkedInAndLaterChat(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	const url = "https://www.linkedin.com/in/ada-example"
	pid, err := st.EnsureParticipantByIdentifierContext(ctx, "linkedin", url, "Ada")
	require.NoError(t, err)
	r := importFile(t, st, "linkedin_csv", "First Name,Last Name,URL\nAda,Example,"+url+"\nBen,Example,https://www.linkedin.com/in/ben-example\n", false)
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

	const fallback = "First Name,Last Name,URL,Email Address,Connected On\nDan,Example,,one@example.com,01 Jan 2020\nDan,Example,,two@example.com,01 Jan 2020\nDan,Example,,,02 Jan 2020\nDan,Example,,,03 Jan 2020\n"
	assert.Equal(t, 4, importFile(t, st, "linkedin_csv", fallback, false).Counts.Created)
	assert.Equal(t, 4, importFile(t, st, "linkedin_csv", fallback, false).Counts.Matched)
}

func TestPersonImportMergeAndSplit(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	left := storetest.MustPromotedPerson(ctx, t, st, "left@example.com", "Left")
	right := storetest.MustPromotedPerson(ctx, t, st, "right@example.com", "Right")
	data := "BEGIN:VCARD\nVERSION:3.0\nUID:right-contact\nFN:Right\nEMAIL:right@example.com\nEND:VCARD\n"
	assert.Equal(t, 1, importFile(t, st, "vcard", data, false).Counts.Matched)
	right, err := st.GetPersonContext(ctx, right.ID)
	require.NoError(t, err)
	pair, _, err := st.UpsertIdentityMatchCandidateContext(ctx, store.IdentityMatchCandidateInput{
		LeftKind: store.IdentityMatchPerson, LeftID: left.ID, RightKind: store.IdentityMatchPerson, RightID: right.ID,
		Basis: store.IdentityMatchEmail, State: store.IdentityMatchStateCandidate, Source: store.ProvenanceVCardImport,
	})
	require.NoError(t, err)
	_, err = st.DecideIdentityMatchCandidateContext(ctx, pair.ID, store.IdentityMatchStateAccepted, "user", nil)
	require.ErrorIs(t, err, store.ErrPersonBindingConflict)
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: left.ID, AbsorbedID: right.ID, ExpectedSurvivorRevision: left.Revision, ExpectedAbsorbedRevision: right.Revision, IdempotencyKey: "import-pair-merge", Actor: "user"})
	require.NoError(t, err)
	candidates, err := st.ListIdentityMatchCandidatesContext(ctx, []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
	require.NoError(t, err)
	assert.Empty(t, candidates)
	detail, err := st.GetPersonMergeContext(ctx, merged.Merge.ID)
	require.NoError(t, err)
	assert.Equal(t, "user", detail.Merge.Actor)
	// Only the external key can resolve the retired UID now.
	data = strings.ReplaceAll(data, "EMAIL:right@example.com\n", "")
	assert.Equal(t, 1, importFile(t, st, "vcard", data, false).Counts.Matched)
	_, err = st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{SourcePersonID: left.ID, MergeID: merged.Merge.ID, ParticipantIDs: right.ParticipantIDs, ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "import-pair-split", Actor: "user"})
	require.NoError(t, err)
}

func TestPersonImportPhoneNumbers(t *testing.T) {
	f := storetest.New(t)
	curatedContact(f, store.ContactAddressPhone, "+12025550100", nil)
	for _, number := range []string{"(202) 555-0100", "1 202 555 0100"} {
		r := importFile(t, f.Store, "google_csv", "Name,Phone 1 - Value\nAda,"+number+"\n", true)
		assert.Equal(t, 1, r.Counts.Matched, number)
		assert.Empty(t, r.Entries)
	}
	for _, number := range []string{"555-0100", "612 345 678", "06 12 34 56 78", "0412 345 678", "+12025550100,99", "+12025550100x99", "tel:+12025550100;ext=99"} {
		r := importFile(t, f.Store, "vcard", "BEGIN:VCARD\nVERSION:4.0\nFN:Ada\nTEL:"+number+"\nEND:VCARD\n", true)
		assert.Equal(t, 1, r.Counts.Created, number)
		require.Len(t, r.Entries, 1, number)
		assert.Equal(t, []string{number}, r.Entries[0].Unapplied)
	}
}

func TestPersonImportReexport(t *testing.T) {
	for _, tc := range []struct{ format, data string }{
		{"google_csv", "Name,Notes,Labels\nAda,One,Friends\nAda,Two,Friends\n"},
		{"vcard", "BEGIN:VCARD\nVERSION:3.0\nFN:Ada\nADR:;;One;;;;\nCATEGORIES:Friends\nEND:VCARD\nBEGIN:VCARD\nVERSION:3.0\nFN:Ada\nADR:;;Two;;;;\nCATEGORIES:Friends\nEND:VCARD\n"},
	} {
		t.Run(tc.format, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			assert.Equal(t, 2, importFile(t, st, tc.format, tc.data, false).Counts.Created)
			again := strings.ReplaceAll(tc.data, "Friends", "Team")
			assert.Equal(t, 2, importFile(t, st, tc.format, again, false).Counts.Matched)
		})
	}
}
