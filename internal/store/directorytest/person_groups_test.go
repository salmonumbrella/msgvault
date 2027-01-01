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

	greek, err := st.CreatePersonGroupContext(ctx, "ΟΣ", "")
	require.NoError(err)
	assert.Equal("ΟΣ", greek.Name)
	_, err = st.PatchPersonGroupContext(ctx, first.ID, new("ος"), nil)
	require.ErrorIs(err, store.ErrPersonGroupNameTaken)
	_, err = st.CreatePersonGroupContext(ctx, " ος ", "")
	require.ErrorIs(err, store.ErrPersonGroupNameTaken)
	_, err = st.PatchPersonGroupContext(ctx, first.ID, new("ΣΟΣ"), nil)
	require.NoError(err)
	_, err = st.CreatePersonGroupContext(ctx, "σος", "")
	require.ErrorIs(err, store.ErrPersonGroupNameTaken)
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
	for _, mode := range []string{
		"exact", "deleted", "readded", "same-newest", "same-oldest",
		"chain", "chain-delete", "chain-remove", "overlap", "overlap-delete", "overlap-remove",
	} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), storetest.New(t).Store
			require, assert := require.New(t), assert.New(t)
			merge := func(key string, survivor, absorbed store.Person) *store.PersonMergeResult {
				t.Helper()
				result, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
					SurvivorID: survivor.ID, AbsorbedID: absorbed.ID, ExpectedSurvivorRevision: survivor.Revision,
					ExpectedAbsorbedRevision: absorbed.Revision, IdempotencyKey: key, Actor: "test"})
				require.NoError(err)
				return result
			}
			undo := func(key string, source store.Person, mergeID int64, absorbed store.Person) *store.PersonSplitResult {
				t.Helper()
				result, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
					SourcePersonID: source.ID, MergeID: mergeID, ParticipantIDs: absorbed.ParticipantIDs,
					ExpectedSourceRevision: source.Revision, IdempotencyKey: key, Actor: "test"})
				require.NoError(err)
				return result
			}
			check := func(person store.Person, ids ...int64) []store.PersonGroup {
				t.Helper()
				groups, err := st.ListPersonGroupsForPersonContext(ctx, person.ID)
				require.NoError(err)
				var got []int64
				for _, g := range groups {
					got = append(got, g.ID)
				}
				assert.Equal(ids, got)
				return groups
			}
			a := storetest.MustPromotedPerson(ctx, t, st, "a@example.com", "A")
			b := storetest.MustPromotedPerson(ctx, t, st, "b@example.com", "B")
			shared, err := st.CreatePersonGroupContext(ctx, "Shared", "")
			require.NoError(err)
			board, err := st.CreatePersonGroupContext(ctx, "Board", "")
			require.NoError(err)
			_, err = st.AddPersonGroupMembersContext(ctx, shared.ID, []int64{a.ID, b.ID})
			require.NoError(err)
			_, err = st.AddPersonGroupMembersContext(ctx, board.ID, []int64{b.ID})
			require.NoError(err)
			first := merge("first", *a, *b)
			source := first.Person
			groups, err := st.ListPersonGroupsForPersonContext(ctx, source.ID)
			require.NoError(err)
			require.Len(groups, 2)
			assert.Equal(1, groups[0].MemberCount)
			assert.Equal(1, groups[1].MemberCount)
			wantA, wantB := []int64{shared.ID}, []int64{shared.ID, board.ID}
			switch mode {
			case "deleted":
				require.NoError(st.DeletePersonGroupContext(ctx, board.ID))
				wantB = wantA
			case "readded":
				_, err = st.RemovePersonGroupMembersContext(ctx, board.ID, []int64{source.ID})
				require.NoError(err)
				_, err = st.AddPersonGroupMembersContext(ctx, board.ID, []int64{source.ID})
				require.NoError(err)
				wantA, wantB = wantB, wantA
			case "same-newest", "same-oldest":
				c := storetest.MustPromotedPerson(ctx, t, st, "c@example.com", "C")
				_, err = st.AddPersonGroupMembersContext(ctx, board.ID, []int64{c.ID})
				require.NoError(err)
				second := merge("second", source, *c)
				source = second.Person
				wantC := []int64{board.ID}
				if mode == "same-oldest" {
					first, second = second, first
					b, c = c, b
					wantB, wantC = wantC, wantB
				}
				split := undo("undo-one", source, second.Merge.ID, *c)
				assert.True(split.ExactReversal)
				check(split.SourcePerson, shared.ID, board.ID)
				check(split.NewPerson, wantC...)
				source = split.SourcePerson
			case "chain", "overlap", "chain-delete", "chain-remove", "overlap-delete", "overlap-remove":
				c := storetest.MustPromotedPerson(ctx, t, st, "c@example.com", "C")
				var wantC []int64
				if mode == "overlap" || mode == "overlap-delete" || mode == "overlap-remove" {
					_, err = st.AddPersonGroupMembersContext(ctx, board.ID, []int64{c.ID})
					require.NoError(err)
					wantC = []int64{board.ID}
				}
				second := merge("second", *c, source)
				switch mode {
				case "chain-delete", "overlap-delete":
					wantC = nil
					require.NoError(st.DeletePersonGroupContext(ctx, board.ID))
					wantB = wantA
				case "chain-remove", "overlap-remove":
					wantC = nil
					_, err = st.RemovePersonGroupMembersContext(ctx, board.ID, []int64{c.ID})
					require.NoError(err)
					wantB = wantA
				}
				split := undo("undo-one", second.Person, second.Merge.ID, source)
				assert.Equal(mode != "overlap-delete" && mode != "overlap-remove", split.ExactReversal)
				check(split.SourcePerson, wantC...)
				source = split.NewPerson
			}
			split := undo("undo-last", source, first.Merge.ID, *b)
			// Undoing B first breaks the survivor lineage recorded by the C merge.
			assert.Equal(mode != "same-oldest" && mode != "overlap-delete" && mode != "overlap-remove", split.ExactReversal)
			groups = check(split.SourcePerson, wantA...)
			require.NotEmpty(groups)
			assert.Equal(2, groups[0].MemberCount)
			check(split.NewPerson, wantB...)
		})
	}
}
