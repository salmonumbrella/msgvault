package directorytest

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func mergeHistoryPeople(t *testing.T, st *store.Store, survivor, absorbed *store.Person) *store.PersonMergeResult {
	t.Helper()
	result, err := st.MergePersonsContext(t.Context(), store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision,
		IdempotencyKey: absorbed.VCardUID, Actor: "test",
	})
	require.NoError(t, err)
	return result
}

func TestRecentPersonMerges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	person := func(name string) *store.Person {
		return storetest.MustPromotedPerson(ctx, t, st, name+"@example.com", name)
	}
	first := mergeHistoryPeople(t, st, person("Ada"), person("Bea"))
	second := mergeHistoryPeople(t, st, person("Cam"), person("Dan"))
	page, err := st.ListRecentPersonMergesContext(ctx, 0, 0)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.Equal(t, second.Merge.ID, page[0].Merge.ID)
	assert.Equal(t, first.Merge.ID, page[1].Merge.ID)
	for i := range page {
		one, err := st.ListRecentPersonMergesContext(ctx, 1, i)
		require.NoError(t, err)
		assert.Equal(t, page[i:i+1], one)
	}
}

func TestPersonSuccessor(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"chain", "split chain", "split earlier", "undo both", "undo both then merge",
		"split remaining", "merge into earlier", "partial then merge", "restored twice", "reused", "partial", "deleted",
	} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			first, err := st.EnsureParticipant("first@example.com", "First", "example.com")
			require.NoError(t, err)
			second, err := st.EnsureParticipant("second@example.com", "Second", "example.com")
			require.NoError(t, err)
			_, err = st.LinkParticipants(first, second)
			require.NoError(t, err)
			old, _, err := st.CreatePersonFromParticipant(first)
			require.NoError(t, err)
			var want *store.Person
			if scenario == "deleted" {
				require.NoError(t, st.DeletePersonContext(ctx, old.ID, old.Revision))
			} else {
				middle := storetest.MustPromotedPerson(ctx, t, st, "middle@example.com", "Middle")
				merged := mergeHistoryPeople(t, st, middle, old)
				split := func(m *store.PersonMergeResult, ids []int64) *store.PersonSplitResult {
					t.Helper()
					result, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
						SourcePersonID: m.Person.ID, MergeID: m.Merge.ID, ParticipantIDs: ids,
						ExpectedSourceRevision: m.Person.Revision, IdempotencyKey: "split-" + m.Merge.AbsorbedVCardUID, Actor: "test",
					})
					require.NoError(t, err)
					return result
				}
				ids := []int64{first, second}
				switch scenario {
				case "chain", "split chain", "split earlier", "undo both", "undo both then merge",
					"split remaining", "merge into earlier":
					last := storetest.MustPromotedPerson(ctx, t, st, "last@example.com", "Last")
					next := mergeHistoryPeople(t, st, last, &merged.Person)
					want = &next.Person
					switch scenario {
					case "split chain":
						want = &split(next, merged.Person.ParticipantIDs).NewPerson
					case "undo both", "undo both then merge":
						restored := split(next, merged.Person.ParticipantIDs)
						earlier := split(&store.PersonMergeResult{Person: restored.NewPerson, Merge: merged.Merge}, ids)
						want = &earlier.SourcePerson
						if scenario == "undo both then merge" {
							want = &mergeHistoryPeople(t, st, &restored.SourcePerson, want).Person
						}
						old = middle
					case "split earlier", "split remaining", "merge into earlier":
						earlier := split(&store.PersonMergeResult{Person: next.Person, Merge: merged.Merge}, ids)
						switch scenario {
						case "split remaining":
							next.Person = earlier.SourcePerson
							want = &split(next, middle.ParticipantIDs).NewPerson
						case "merge into earlier":
							want = &mergeHistoryPeople(t, st, &earlier.NewPerson, &earlier.SourcePerson).Person
						}
						old = middle
					}
				case "partial then merge":
					part := split(merged, ids[:1])
					want = &mergeHistoryPeople(t, st, &part.NewPerson, &part.SourcePerson).Person
				case "partial":
					split(merged, ids[:1])
				case "restored twice":
					restored := &split(merged, ids).NewPerson
					last := storetest.MustPromotedPerson(ctx, t, st, "last@example.com", "Last")
					want = &split(mergeHistoryPeople(t, st, last, restored), ids).NewPerson
				case "reused":
					restored := &split(merged, ids).NewPerson
					require.NoError(t, st.DeletePersonContext(ctx, restored.ID, restored.Revision))
					_, created, err := st.CreatePersonFromParticipant(first)
					require.NoError(t, err)
					require.True(t, created)
				}
			}
			got, err := st.GetPersonSuccessorContext(ctx, old.ID)
			if want == nil {
				require.ErrorIs(t, err, store.ErrPersonNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, want.ID, got.PersonID)
			assert.Equal(t, scenario == "restored twice" || scenario == "undo both", got.Restored)
			if want.DisplayName != nil {
				assert.Equal(t, *want.DisplayName, got.DisplayName)
			}
		})
	}
}
