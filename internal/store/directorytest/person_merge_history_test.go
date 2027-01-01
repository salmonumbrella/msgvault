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
	for _, scenario := range []string{"chain", "restored", "partial", "deleted", "living"} {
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
			switch scenario {
			case "deleted":
				require.NoError(t, st.DeletePersonContext(ctx, old.ID, old.Revision))
			case "chain", "restored", "partial":
				middle := storetest.MustPromotedPerson(ctx, t, st, "middle@example.com", "Middle")
				merged := mergeHistoryPeople(t, st, middle, old)
				if scenario == "chain" {
					last := storetest.MustPromotedPerson(ctx, t, st, "last@example.com", "Last")
					want = &mergeHistoryPeople(t, st, last, &merged.Person).Person
					break
				}
				ids := []int64{first, second}
				if scenario == "partial" {
					ids = ids[:1]
				}
				split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
					SourcePersonID: middle.ID, MergeID: merged.Merge.ID, ParticipantIDs: ids,
					ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "split", Actor: "test",
				})
				require.NoError(t, err)
				if scenario == "restored" {
					want = &split.NewPerson
				}
			}
			got, err := st.GetPersonSuccessorContext(ctx, old.ID)
			if want == nil {
				require.ErrorIs(t, err, store.ErrPersonNotFound)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, want.ID, got.PersonID)
			assert.Equal(t, scenario == "restored", got.Restored)
			if want.DisplayName != nil {
				assert.Equal(t, *want.DisplayName, got.DisplayName)
			}
		})
	}
}
