package directorytest

import (
	"context"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonGroupCatalog(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), storetest.New(t).Store
	require, assert := require.New(t), assert.New(t)
	first, err := st.CreatePersonGroupContext(ctx, " Investors ", " ")
	require.NoError(err)
	assert.Equal("Investors", first.Name)
	assert.Equal("users", first.Icon)
	_, err = st.CreatePersonGroupContext(ctx, " INVESTORS", "")
	require.ErrorIs(err, store.ErrPersonGroupNameTaken)
	second, err := st.CreatePersonGroupContext(ctx, "Board", " anchor ")
	require.NoError(err)
	assert.Equal("anchor", second.Icon)
	assert.Greater(second.Position, first.Position)
	_, err = st.PatchPersonGroupContext(ctx, second.ID, new("investors "), nil)
	require.ErrorIs(err, store.ErrPersonGroupNameTaken)
	updated, err := st.PatchPersonGroupContext(ctx, second.ID, new(" Advisors "), nil)
	require.NoError(err)
	assert.Equal("anchor", updated.Icon)
	updated, err = st.PatchPersonGroupContext(ctx, second.ID, nil, new(""))
	require.NoError(err)
	assert.Equal("Advisors", updated.Name)
	assert.Equal("users", updated.Icon)
	for _, order := range [][]int64{{first.ID}, {second.ID, second.ID}, {first.ID, second.ID, second.ID}, {first.ID, 9999}} {
		_, err = st.ReorderPersonGroupsContext(ctx, order)
		require.ErrorIs(err, store.ErrInvalidPersonGroup)
	}
	groups, err := st.ReorderPersonGroupsContext(ctx, []int64{second.ID, first.ID})
	require.NoError(err)
	require.Len(groups, 2)
	assert.Equal(second.ID, groups[0].ID)
	assert.Less(groups[0].Position, groups[1].Position)
	person := storetest.MustPromotedPerson(ctx, t, st, "ada@example.com", "Ada")
	_, err = st.AddPersonGroupMembersContext(ctx, second.ID, []int64{person.ID})
	require.NoError(err)
	require.NoError(st.DeletePersonGroupContext(ctx, second.ID))
	groups, err = st.ListPersonGroupsForPersonContext(ctx, person.ID)
	require.NoError(err)
	assert.Empty(groups)
	after, err := st.GetPersonContext(ctx, person.ID)
	require.NoError(err)
	assert.Equal(person.Revision, after.Revision)
}

func TestPersonGroupMembers(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), storetest.New(t).Store
	require, assert := require.New(t), assert.New(t)
	g, err := st.CreatePersonGroupContext(ctx, "Board", "")
	require.NoError(err)
	people, err := dbcore.QueryIDs(ctx, st.Core(), nil, `WITH RECURSIVE batch(n) AS (
        SELECT 1 UNION ALL SELECT n + 1 FROM batch WHERE n < 500
    ) INSERT INTO persons(vcard_uid) SELECT 'group-member-' || n FROM batch RETURNING id`)
	require.NoError(err)
	slices.Sort(people)
	require.Len(people, 500)
	for _, missing := range []int64{-1, 0, people[499] + 1} {
		_, err = st.AddPersonGroupMembersContext(ctx, g.ID, []int64{people[0], missing})
		require.ErrorIs(err, store.ErrPersonNotFound)
	}
	for _, change := range []func(context.Context, int64, []int64) ([]int64, error){
		st.AddPersonGroupMembersContext, st.RemovePersonGroupMembersContext,
	} {
		_, err = change(ctx, g.ID, nil)
		require.ErrorIs(err, store.ErrInvalidPersonGroup)
		_, err = change(ctx, g.ID, append(slices.Clone(people), people[0]))
		require.ErrorIs(err, store.ErrTooManyPeople)
	}
	changed, err := st.AddPersonGroupMembersContext(ctx, g.ID, people)
	require.NoError(err)
	assert.Equal(people, changed)
	changed, err = st.AddPersonGroupMembersContext(ctx, g.ID, people[:2])
	require.NoError(err)
	assert.Equal([]int64{}, changed)
	groups, err := st.ListPersonGroupsForPersonContext(ctx, people[0])
	require.NoError(err)
	require.Len(groups, 1)
	assert.Equal(500, groups[0].MemberCount)
	changed, err = st.RemovePersonGroupMembersContext(ctx, g.ID, []int64{people[1], people[0], people[1], people[499] + 1})
	require.NoError(err)
	assert.Equal(people[:2], changed)
	changed, err = st.AddPersonGroupMembersContext(ctx, g.ID, []int64{people[1], people[0], people[0]})
	require.NoError(err)
	assert.Equal(people[:2], changed)
	changed, err = st.RemovePersonGroupMembersContext(ctx, g.ID, people)
	require.NoError(err)
	assert.Equal(people, changed)
}

func TestPersonGroupMergeUndo(t *testing.T) {
	for _, mode := range []string{"exact", "chain", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), storetest.New(t).Store
			require, assert := require.New(t), assert.New(t)
			a := storetest.MustPromotedPerson(ctx, t, st, "a@example.com", "A")
			b := storetest.MustPromotedPerson(ctx, t, st, "b@example.com", "B")
			shared, err := st.CreatePersonGroupContext(ctx, "Shared", "")
			require.NoError(err)
			only, err := st.CreatePersonGroupContext(ctx, "Only B", "")
			require.NoError(err)
			_, err = st.AddPersonGroupMembersContext(ctx, shared.ID, []int64{a.ID, b.ID})
			require.NoError(err)
			_, err = st.AddPersonGroupMembersContext(ctx, only.ID, []int64{b.ID})
			require.NoError(err)
			first, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
				SurvivorID: a.ID, AbsorbedID: b.ID, ExpectedSurvivorRevision: a.Revision, ExpectedAbsorbedRevision: b.Revision,
				IdempotencyKey: "group-first", Actor: "test"})
			require.NoError(err)
			groups, err := st.ListPersonGroupsForPersonContext(ctx, a.ID)
			require.NoError(err)
			require.Len(groups, 2)
			assert.Equal(1, groups[0].MemberCount)
			assert.Equal(1, groups[1].MemberCount)
			source := first.Person
			switch mode {
			case "deleted":
				require.NoError(st.DeletePersonGroupContext(ctx, only.ID))
			case "chain":
				c := storetest.MustPromotedPerson(ctx, t, st, "c@example.com", "C")
				second, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
					SurvivorID: c.ID, AbsorbedID: a.ID, ExpectedSurvivorRevision: c.Revision, ExpectedAbsorbedRevision: source.Revision,
					IdempotencyKey: "group-second", Actor: "test"})
				require.NoError(err)
				later, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
					SourcePersonID: c.ID, MergeID: second.Merge.ID, ParticipantIDs: source.ParticipantIDs,
					ExpectedSourceRevision: second.Person.Revision, IdempotencyKey: "undo-second", Actor: "test"})
				require.NoError(err)
				require.True(later.ExactReversal)
				source = later.NewPerson
			}
			split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
				SourcePersonID: source.ID, MergeID: first.Merge.ID, ParticipantIDs: b.ParticipantIDs,
				ExpectedSourceRevision: source.Revision, IdempotencyKey: "undo-first", Actor: "test"})
			require.NoError(err)
			assert.True(split.ExactReversal)
			groups, err = st.ListPersonGroupsForPersonContext(ctx, split.SourcePerson.ID)
			require.NoError(err)
			require.Len(groups, 1)
			assert.Equal(shared.ID, groups[0].ID)
			assert.Equal(2, groups[0].MemberCount)
			groups, err = st.ListPersonGroupsForPersonContext(ctx, split.NewPerson.ID)
			require.NoError(err)
			if mode == "deleted" {
				require.Len(groups, 1)
			} else {
				require.Len(groups, 2)
				assert.Equal(only.ID, groups[1].ID)
			}
			assert.Equal(shared.ID, groups[0].ID)
		})
	}
}
