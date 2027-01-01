package directorytest

import (
	"context"
	"slices"
	"strings"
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
	type merge struct{ from, into string }
	type undo struct {
		source, restore, want string
		partial               bool
	}
	chain := []merge{{"D", "B"}, {"B", "A"}}
	same := []merge{{"B", "A"}, {"C", "A"}}
	empty := []undo{{"A", "BD", "", false}, {"B", "D", "", false}}
	for _, tc := range []struct {
		name, members string
		merges        []merge
		edit          string
		undos         []undo
	}{
		{"shared-inner", "ABC", []merge{{"C", "B"}, {"B", "A"}}, "", []undo{{"A", "C", "AC", false}}},
		{"separate-branches", "BD", []merge{{"D", "A"}, {"B", "C"}, {"C", "A"}}, "", []undo{{"A", "D", "AD", false}, {"A", "B", "BD", false}}},
		{"nested", "CD", []merge{{"D", "B"}, {"B", "A"}, {"C", "A"}}, "", []undo{{"A", "BD", "AB", false}, {"B", "D", "AD", false}}},
		{"newest-first", "BC", same, "", []undo{{"A", "C", "AC", false}, {"A", "B", "BC", false}}},
		{"oldest-first", "BC", same, "", []undo{{"A", "B", "AB", false}, {"A", "C", "BC", true}}},
		{"chain", "D", chain, "", []undo{{"A", "BD", "B", false}, {"B", "D", "D", false}}},
		{"inner-first", "BD", chain, "", []undo{{"A", "D", "AD", false}, {"A", "B", "AD", true}}},
		{"chain-remove", "D", chain, "remove", empty},
		{"chain-delete", "D", chain, "delete", empty},
		{"overlap-remove", "AD", chain, "remove", empty},
		{"overlap-delete", "AD", chain, "delete", empty},
		{"readded", "B", []merge{{"B", "A"}}, "readd", []undo{{"A", "B", "A", false}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), storetest.New(t).Store
			require, assert := require.New(t), assert.New(t)
			board, err := st.CreatePersonGroupContext(ctx, "Board", "")
			require.NoError(err)
			people := map[string]store.Person{}
			participants := map[string][]int64{}
			for _, m := range tc.merges {
				for _, name := range []string{m.from, m.into} {
					if _, ok := people[name]; ok {
						continue
					}
					p := storetest.MustPromotedPerson(ctx, t, st, name+"@example.com", name)
					people[name], participants[name] = *p, p.ParticipantIDs
					if strings.Contains(tc.members, name) {
						_, err := st.AddPersonGroupMembersContext(ctx, board.ID, []int64{p.ID})
						require.NoError(err)
					}
				}
			}
			mergeIDs := map[string]int64{}
			for _, m := range tc.merges {
				from, into := people[m.from], people[m.into]
				result, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
					SurvivorID: into.ID, AbsorbedID: from.ID, ExpectedSurvivorRevision: into.Revision,
					ExpectedAbsorbedRevision: from.Revision, IdempotencyKey: "merge-" + m.from, Actor: "test"})
				require.NoError(err)
				mergeIDs[m.from], people[m.into] = result.Merge.ID, result.Person
				delete(people, m.from)
			}
			if tc.edit == "delete" {
				require.NoError(st.DeletePersonGroupContext(ctx, board.ID))
			} else if tc.edit != "" {
				ids := []int64{people["A"].ID}
				groups, err := st.ListPersonGroupsForPersonContext(ctx, ids[0])
				require.NoError(err)
				require.Len(groups, 1)
				assert.Equal(1, groups[0].MemberCount)
				added, err := st.AddPersonGroupMembersContext(ctx, board.ID, ids)
				require.NoError(err)
				assert.Equal([]int64{}, added)
				changed, err := st.RemovePersonGroupMembersContext(ctx, board.ID, ids)
				require.NoError(err)
				assert.Equal(ids, changed)
				if tc.edit == "readd" {
					_, err = st.AddPersonGroupMembersContext(ctx, board.ID, ids)
					require.NoError(err)
				}
			}
			for _, u := range tc.undos {
				// The first letter identifies the merge. Include only addresses still on the source.
				name, source := u.restore[:1], people[u.source]
				var ids []int64
				for letter := range strings.SplitSeq(u.restore, "") {
					ids = append(ids, participants[letter]...)
				}
				split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
					SourcePersonID: source.ID, MergeID: mergeIDs[name], ParticipantIDs: ids,
					ExpectedSourceRevision: source.Revision, IdempotencyKey: "undo-" + name, Actor: "test"})
				require.NoError(err)
				assert.Equal(!u.partial, split.ExactReversal)
				if tc.name == "inner-first" && u.partial {
					assert.True(slices.ContainsFunc(split.AmbiguousRows, func(row store.PersonMergeRowRef) bool {
						return row.TableName == "person_group_members"
					}))
				}
				people[u.source], people[name] = split.SourcePerson, split.NewPerson
				var members []string
				for label, person := range people {
					groups, err := st.ListPersonGroupsForPersonContext(ctx, person.ID)
					require.NoError(err)
					if len(groups) > 0 {
						require.Len(groups, 1)
						assert.Equal(board.ID, groups[0].ID)
						members = append(members, label)
					}
				}
				assert.ElementsMatch(strings.Split(u.want, ""), members, "after undoing %s", name)
				groups, err := st.ListPersonGroupsContext(ctx)
				require.NoError(err)
				if tc.edit == "delete" {
					assert.Empty(groups)
				} else {
					require.Len(groups, 1)
					assert.Equal(len(u.want), groups[0].MemberCount)
				}
			}
		})
	}
}
