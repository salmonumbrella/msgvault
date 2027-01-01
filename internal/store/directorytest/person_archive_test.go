package directorytest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonArchive(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), storetest.New(t).Store
	require, assert := require.New(t), assert.New(t)
	a := storetest.MustPromotedPerson(ctx, t, st, "ada@example.com", "Ada")
	b := storetest.MustPromotedPerson(ctx, t, st, "bo@example.com", "Bo")
	_, err := st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
		PersonID: a.ID, DefinitionSlug: store.AttributeSlugContactFrequency,
		Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(21))}, Source: store.ProvenanceUser,
	})
	require.NoError(err)
	group, err := st.CreatePersonGroupContext(ctx, "Board", "")
	require.NoError(err)
	_, err = st.AddPersonGroupMembersContext(ctx, group.ID, []int64{a.ID})
	require.NoError(err)
	check := func(count int) {
		t.Helper()
		groups, err := st.ListPersonGroupsForPersonContext(ctx, a.ID)
		require.NoError(err)
		require.Len(groups, 1)
		assert.Equal(count, groups[0].MemberCount)
		page, err := st.DirectoryPeoplePageContext(ctx, store.DirectoryPeopleQuery{Cadence: "listed"})
		require.NoError(err)
		require.NotNil(page.CadenceCoverage)
		assert.Equal(count+1, page.CadenceCoverage.Total)
		assert.Len(page.People, count)
	}
	check(1)
	_, err = st.SetPeopleArchiveContext(ctx, []int64{a.ID, b.ID + 1}, true)
	require.ErrorIs(err, store.ErrPersonNotFound)
	_, err = st.SetPeopleArchiveContext(ctx, make([]int64, store.MaxPersonBatch+1), true)
	require.ErrorIs(err, store.ErrTooManyPeople)
	first, err := st.SetPeopleArchiveContext(ctx, []int64{b.ID, a.ID, b.ID}, true)
	require.NoError(err)
	assert.Equal([]int64{a.ID, b.ID}, first)
	state, err := st.GetPersonArchiveContext(ctx, a.ID)
	require.NoError(err)
	require.NotNil(state.ArchivedAt)
	again, err := st.SetPersonArchiveContext(ctx, a.ID, true)
	require.NoError(err)
	assert.Equal(state, again)
	page, err := st.DirectoryPeoplePageContext(ctx, store.DirectoryPeopleQuery{})
	require.NoError(err)
	assert.Empty(page.People)
	page, err = st.DirectoryPeoplePageContext(ctx, store.DirectoryPeopleQuery{Archived: "only", GroupID: group.ID, Cadence: "listed"})
	require.NoError(err)
	require.Len(page.People, 1)
	assert.Equal(a.ID, page.People[0].ID)
	assert.Equal(state.ArchivedAt, page.People[0].ArchivedAt)
	linked, err := st.DirectoryPeopleForParticipantsAtContext(ctx, a.ParticipantIDs, time.Now())
	require.NoError(err)
	assert.Equal(a.ID, linked[a.ParticipantIDs[0]].ID)
	_, err = st.SetPersonArchiveContext(ctx, b.ID, false)
	require.NoError(err)
	check(0)
	changed, err := st.SetPeopleArchiveContext(ctx, first, false)
	require.NoError(err)
	assert.Equal([]int64{a.ID}, changed)
	check(1)
}

func TestPersonArchiveMergeUndo(t *testing.T) {
	for _, tc := range []struct {
		name               string
		survivor, absorbed bool
	}{
		{"neither", false, false}, {"survivor", true, false}, {"absorbed", false, true}, {"both", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), storetest.New(t).Store
			require, assert := require.New(t), assert.New(t)
			a := storetest.MustPromotedPerson(ctx, t, st, "ada@example.com", "Ada")
			before, err := st.SetPersonArchiveContext(ctx, a.ID, tc.survivor)
			require.NoError(err)
			type undo struct {
				mergeID int64
				person  *store.Person
				state   *store.PersonArchive
			}
			var merges []undo
			for _, name := range []string{"Bo", "Cal"} {
				p := storetest.MustPromotedPerson(ctx, t, st, name+"@example.com", name)
				state, err := st.SetPersonArchiveContext(ctx, p.ID, tc.absorbed)
				require.NoError(err)
				m, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
					SurvivorID: a.ID, AbsorbedID: p.ID, ExpectedSurvivorRevision: a.Revision, ExpectedAbsorbedRevision: p.Revision,
					IdempotencyKey: "merge-" + name, Actor: "test"})
				require.NoError(err)
				a = &m.Person
				after, err := st.GetPersonArchiveContext(ctx, a.ID)
				require.NoError(err)
				assert.Equal(before, after)
				merges = append(merges, undo{m.Merge.ID, p, state})
			}
			edited, err := st.SetPersonArchiveContext(ctx, a.ID, !tc.survivor)
			require.NoError(err)
			if tc.survivor {
				merges[0], merges[1] = merges[1], merges[0]
			}
			for i, u := range merges {
				split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
					SourcePersonID: a.ID, MergeID: u.mergeID, ParticipantIDs: u.person.ParticipantIDs, ExpectedSourceRevision: a.Revision,
					IdempotencyKey: "undo-" + u.person.VCardUID, Actor: "test"})
				require.NoError(err)
				a = &split.SourcePerson
				current, err := st.GetPersonArchiveContext(ctx, a.ID)
				require.NoError(err)
				assert.Equal(edited, current)
				restored, err := st.GetPersonArchiveContext(ctx, split.NewPerson.ID)
				require.NoError(err)
				// The second split is partial when the older merge was undone first.
				assert.Equal(i == 0 || tc.survivor, split.ExactReversal)
				assert.Equal(u.state.ArchivedAt, restored.ArchivedAt)
			}
		})
	}
}
