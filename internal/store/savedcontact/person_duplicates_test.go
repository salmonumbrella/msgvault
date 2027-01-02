package savedcontact_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestDuplicateScanAfterImport(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	for _, name := range []string{"Ben Sample", "Ben Sample", "Ada Example", "Cam Example"} {
		_, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
	}
	matched := storetest.MustPromotedPerson(ctx, t, st, "ada@example.com", "Ada Example")
	for _, preview := range []bool{true, false} {
		report := importFile(t, st, "google_csv", "Name,Email 1 - Value\nCam Example,cam@example.com\nAda Example,ada@example.com\n", preview)
		require.Equal(t, 1, report.Counts.Matched)
		pairs, err := st.ListIdentityMatchReviewsContext(ctx, nil, 10, 0)
		require.NoError(t, err)
		if preview {
			assert.Empty(t, pairs)
			continue
		}
		require.Len(t, pairs, 2)
		assert.ElementsMatch(t, []string{"Ada Example", "Cam Example"}, []string{pairs[0].Review.Left.Name, pairs[1].Review.Left.Name})
		assert.Contains(t, []int64{pairs[0].RightID, pairs[1].RightID}, matched.ID)
	}
	require.Len(t, scanDuplicates(t, st, 1), 3)
}

func TestDuplicateScanNotRepeatedOnImportReplay(t *testing.T) {
	st, ctx := testutil.NewTestStore(t), t.Context()
	in, err := contactfile.Parse(ctx, "google_csv", strings.NewReader("Name,Email 1 - Value\nCam Example,cam@example.com\n"))
	require.NoError(t, err)
	in.Receipt = "one-preview"
	first, err := st.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	_, err = st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Cam Example"})
	require.NoError(t, err)
	replay, err := st.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	require.Equal(t, first, replay)
	// The pair is still there to find, so the replay did not scan.
	scanDuplicates(t, st, 1)
}

func scanDuplicates(t *testing.T, st *store.Store, added int) []store.IdentityMatchCandidate {
	t.Helper()
	got, err := st.ScanPersonDuplicatesContext(t.Context())
	require.NoError(t, err)
	assert.Equal(t, added, got.CandidatesAdded)
	rows, err := st.ListIdentityMatchReviewsContext(t.Context(), nil, 500, 0)
	require.NoError(t, err)
	return rows
}

func TestDuplicateScanSharedPhoneSurname(t *testing.T) {
	checkSharedPhoneNames(t, "James White", "Peter James", "First names differ: James and Peter")
}

func TestDuplicateScanSharedPhoneMiddleName(t *testing.T) {
	checkSharedPhoneNames(t, "Ada Example", "Ben Ada Example", "First names differ: Ada and Ben")
}

func checkSharedPhoneNames(t *testing.T, left, right, caution string) {
	t.Helper()
	st, ctx := testutil.NewTestStore(t), t.Context()
	for _, name := range []string{left, right} {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
		_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{
			AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550100",
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
		})
		require.NoError(t, err)
	}
	pairs := scanDuplicates(t, st, 1)
	require.Len(t, pairs, 1)
	require.Equal(t, store.IdentityMatchPhone, pairs[0].Basis)
	require.NotNil(t, pairs[0].Review)
	assert.Equal(t, "check_carefully", pairs[0].Review.Tier)
	assert.Equal(t, []string{caution}, pairs[0].Review.Cautions)
}

func TestDuplicateScanCurrentContacts(t *testing.T) {
	st, ctx := testutil.NewTestStore(t), t.Context()
	storetest.MustPromotedPerson(ctx, t, st, "ada@example.com", "Ada Example")
	b := storetest.MustPromotedPerson(ctx, t, st, "second@example.com", "Ada Example")
	point, err := st.AddPersonContactPointContext(ctx, b.ID, store.PersonContactPointInput{
		AddressKind: store.ContactAddressEmail, OriginalValue: "ADA@example.com", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceCardDAVImport}})
	require.NoError(t, err)
	pairs := scanDuplicates(t, st, 1)
	require.Len(t, pairs, 1)
	pair := pairs[0]
	assert.Equal(t, "Same email address", pair.Review.Reason)
	assert.Equal(t, "ada@example.com", pair.Review.Left.Detail)
	assert.Equal(t, "ada@example.com", pair.Review.Right.Detail)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, b.ID, point.Envelope.ID, nil))
	stale, err := st.GetIdentityMatchReviewContext(ctx, pair.ID)
	require.NoError(t, err)
	assert.Equal(t, "Email not on both people", stale.Review.Reason)
}

func TestDuplicateScanMergeAcrossBases(t *testing.T) {
	for _, state := range []store.IdentityMatchState{store.IdentityMatchStateCandidate, store.IdentityMatchStateRejected} {
		t.Run(string(state), func(t *testing.T) {
			st, ctx := testutil.NewTestStore(t), t.Context()
			a := storetest.MustPromotedPerson(ctx, t, st, "a@example.com", "Ben Sample")
			b := storetest.MustPromotedPerson(ctx, t, st, "b@example.com", "Ada Example")
			c := storetest.MustPromotedPerson(ctx, t, st, "c@example.com", "Ben Sample")
			scanDuplicates(t, st, 1) // Give the weaker name match the lower ID.
			_, err := st.AddPersonContactPointContext(ctx, a.ID, store.PersonContactPointInput{
				AddressKind: store.ContactAddressEmail, OriginalValue: "b@example.com",
				Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
			})
			require.NoError(t, err)
			pairs := scanDuplicates(t, st, 1)
			require.Len(t, pairs, 2)
			require.Equal(t, store.IdentityMatchEmail, pairs[0].Basis)
			require.Equal(t, store.IdentityMatchDisplayName, pairs[1].Basis)
			if state == store.IdentityMatchStateRejected {
				_, err = st.DecideIdentityMatchCandidateContext(ctx, pairs[0].ID, store.IdentityMatchStateRejected, "user", nil)
				require.NoError(t, err)
			}
			_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{
				SurvivorID: b.ID, AbsorbedID: c.ID, ExpectedSurvivorRevision: b.Revision,
				ExpectedAbsorbedRevision: c.Revision, IdempotencyKey: "merge-third", Actor: "user",
			})
			require.NoError(t, err)
			open, err := st.ListIdentityMatchReviewsContext(ctx, []store.IdentityMatchState{store.IdentityMatchStateCandidate}, 10, 0)
			require.NoError(t, err)
			if state == store.IdentityMatchStateRejected {
				assert.Empty(t, open)
			} else {
				require.Len(t, open, 1)
				assert.Equal(t, pairs[0].ID, open[0].ID)
			}
		})
	}
}

func TestDuplicateScanRespectsDecisions(t *testing.T) {
	for _, kind := range []store.IdentityMatchEndpointKind{store.IdentityMatchPerson, store.IdentityMatchParticipant} {
		t.Run(string(kind), func(t *testing.T) {
			st, ctx := testutil.NewTestStore(t), t.Context()
			a := storetest.MustPromotedPerson(ctx, t, st, "a@example.com", "Ben Sample")
			b := storetest.MustPromotedPerson(ctx, t, st, "b@example.com", "Ben Sample")
			left, right := a.ID, b.ID
			if kind == store.IdentityMatchParticipant {
				left, right = a.ParticipantIDs[0], b.ParticipantIDs[0]
			}
			row, _, err := st.UpsertIdentityMatchCandidateContext(ctx, store.IdentityMatchCandidateInput{LeftKind: kind, RightKind: kind, LeftID: left, RightID: right, Basis: store.IdentityMatchPhone, Source: store.ProvenanceVCardImport, State: store.IdentityMatchStateCandidate})
			require.NoError(t, err)
			pairs := scanDuplicates(t, st, 0)
			require.Len(t, pairs, 1)
			assert.Equal(t, row.ID, pairs[0].ID)
			_, err = st.DecideIdentityMatchCandidateContext(ctx, row.ID, store.IdentityMatchStateRejected, "user", nil)
			require.NoError(t, err)
			assert.Equal(t, store.IdentityMatchStateRejected, scanDuplicates(t, st, 0)[0].State)
			c := storetest.MustPromotedPerson(ctx, t, st, "c@example.com", "Ben Sample")
			_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: c.ID, AbsorbedID: b.ID, ExpectedSurvivorRevision: c.Revision, ExpectedAbsorbedRevision: b.Revision, IdempotencyKey: "merge-ben", Actor: "user"})
			require.NoError(t, err)
			pairs = scanDuplicates(t, st, 0)
			require.Len(t, pairs, 1)
			assert.Equal(t, store.IdentityMatchStateRejected, pairs[0].State)
		})
	}
}

func TestDuplicateScanSplit(t *testing.T) {
	st, ctx := testutil.NewTestStore(t), t.Context()
	a := storetest.MustPromotedPerson(ctx, t, st, "a@example.com", "Ben Sample")
	b := storetest.MustPromotedPerson(ctx, t, st, "b@example.com", "Ben Sample")
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{SurvivorID: a.ID, AbsorbedID: b.ID, ExpectedSurvivorRevision: a.Revision, ExpectedAbsorbedRevision: b.Revision, IdempotencyKey: "merge-ben", Actor: "user"})
	require.NoError(t, err)
	_, err = st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{SourcePersonID: a.ID, ExpectedSourceRevision: merged.Person.Revision, MergeID: merged.Merge.ID, ParticipantIDs: b.ParticipantIDs, IdempotencyKey: "split-ben", Actor: "user"})
	require.NoError(t, err)
	assert.Empty(t, scanDuplicates(t, st, 0))
}

func TestDuplicateScanBlocks(t *testing.T) {
	st, ctx := testutil.NewTestStore(t), t.Context()
	for range 21 {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Many"})
		require.NoError(t, err)
		_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{
			AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550100",
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
		})
		require.NoError(t, err)
	}
	assert.Empty(t, scanDuplicates(t, st, 0))
}

func TestDuplicateScanPageOrder(t *testing.T) {
	st, ctx := testutil.NewTestStore(t), t.Context()
	for range 2 {
		_, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Ben Sample"})
		require.NoError(t, err)
	}
	require.Len(t, scanDuplicates(t, st, 1), 1)
	for range 2 {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Sam"})
		require.NoError(t, err)
		_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550100", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
		require.NoError(t, err)
	}
	linked := storetest.MustPromotedPerson(ctx, t, st, "sam@example.com", "Sam")
	_, err := st.RecordContactObservationContext(ctx, linked.ParticipantIDs[0], store.ParticipantContactObservationInput{
		AddressKind: store.ContactAddressPhone, ServiceSlug: new("telegram"), OriginalValue: "(202) 555-0100",
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation},
	})
	require.NoError(t, err)
	pairs := scanDuplicates(t, st, 3)
	require.Len(t, pairs, 4)
	for i, p := range pairs {
		page, err := st.ListIdentityMatchReviewsContext(ctx, nil, 1, i)
		require.NoError(t, err)
		require.Len(t, page, 1)
		assert.Equal(t, p.ID, page[0].ID)
		assert.Equal(t, p.Review, page[0].Review)
		if i < 3 {
			assert.Equal(t, []string{"3 people share this phone number"}, p.Review.Cautions)
		} else {
			assert.Equal(t, "Same name", p.Review.Reason)
		}
	}
}
