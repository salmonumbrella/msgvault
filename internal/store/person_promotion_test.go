package store_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonPromotionSeedsObservedName(t *testing.T) {
	for _, tc := range []struct {
		name         string
		names        []string
		promoteIndex int
		want         *string
	}{
		{name: "named", names: []string{"Alex Example"}, want: new("Alex Example")},
		{name: "nameless", names: []string{""}},
		{name: "blank", names: []string{" \t\n "}},
		{name: "named alias", names: []string{"", "Alex Example"}, want: new("Alex Example")},
		{name: "first named member", names: []string{"Alex Example", "Other Example"}, promoteIndex: 1, want: new("Alex Example")},
		{name: "skip whitespace member", names: []string{"\t\n", "  Alex Example  "}, want: new("Alex Example")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			f := storetest.New(t)
			ids := make([]int64, len(tc.names))
			for i, name := range tc.names {
				ids[i] = f.EnsureParticipant(fmt.Sprintf("promotion-%d@example.com", i), name, "example.com")
				if i > 0 {
					_, err := f.Store.LinkParticipants(ids[0], ids[i])
					require.NoError(err)
				}
			}
			person, created, err := f.Store.CreatePersonFromParticipant(ids[tc.promoteIndex])
			require.NoError(err)
			require.True(created)
			assert.Equal(tc.want, person.DisplayName)
			assert.Equal(int64(1), person.Revision)
			assert.Equal(ids, person.ParticipantIDs)
		})
	}
}

func TestPersonRepromotionPreservesEditedOrClearedName(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value *string
	}{
		{name: "edited", value: new("Custom Example")},
		{name: "cleared"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			f := storetest.New(t)
			id := f.EnsureParticipant("promotion@example.com", "Alex Example", "example.com")
			person, _, err := f.Store.CreatePersonFromParticipant(id)
			require.NoError(err)
			person, err = f.Store.UpdatePersonDisplayName(person.ID, person.Revision, tc.value)
			require.NoError(err)
			got, created, err := f.Store.CreatePersonFromParticipant(id)
			require.NoError(err)
			assert.False(created)
			assert.Equal(person, got)
			got, created, err = f.Store.CreatePersonFromParticipantWithDisplayNameContext(t.Context(), id, new("Replacement"))
			require.NoError(err)
			assert.False(created)
			assert.Equal(person, got)
		})
	}
}

func TestPersonMergePreservesSeededSurvivorName(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f := storetest.New(t)
	a := f.EnsureParticipant("survivor@example.com", "Survivor Example", "example.com")
	b := f.EnsureParticipant("absorbed@example.com", "Absorbed Example", "example.com")
	survivor, _, err := f.Store.CreatePersonFromParticipant(a)
	require.NoError(err)
	absorbed, _, err := f.Store.CreatePersonFromParticipant(b)
	require.NoError(err)
	result, err := f.Store.MergePersonsContext(t.Context(), store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision,
		IdempotencyKey: "promotion-merge", Actor: "test",
	})
	require.NoError(err)
	assert.Equal(new("Survivor Example"), result.Person.DisplayName)
}

func TestPersonPromotionRollsBackDetails(t *testing.T) {
	st := storetest.New(t).Store
	for range 2 {
		_, err := st.CreateOrganizationContext(t.Context(), store.OrganizationInput{Name: "Twin Org", Kind: store.OrganizationKindCompany})
		require.NoError(t, err)
	}
	id, err := st.EnsureParticipant("alex@example.org", "Alex", "example.org")
	require.NoError(t, err)
	for _, input := range []store.PersonCreateInput{
		{Phones: []store.PersonCreateContact{{Value: "invalid"}}},
		{Org: "Twin Org", Address: "123 Example Street"},
	} {
		_, _, err := st.PromoteParticipantContext(t.Context(), id, nil, input)
		require.Error(t, err)
		person, err := st.PersonForParticipantsContext(t.Context(), []int64{id})
		require.NoError(t, err)
		assert.Nil(t, person)
	}
}

func TestPersonPromotionContactOwnership(t *testing.T) {
	f := storetest.New(t)
	other := f.EnsureParticipant("other@example.org", "Other", "example.org")
	owner, _, err := f.Store.CreatePersonFromParticipant(other)
	require.NoError(t, err)
	id := f.EnsureParticipant("alex@example.org", "Alex", "example.org")
	input := store.PersonCreateInput{Emails: []store.PersonCreateContact{{Value: "alex@example.org"}, {Value: "other@example.org"}}}
	_, _, err = f.Store.PromoteParticipantContext(t.Context(), id, nil, input)
	var conflict *store.PersonContactExistsError
	require.ErrorAs(t, err, &conflict)
	assert.Equal(t, owner.ID, conflict.PersonID)
	person, err := f.Store.PersonForParticipantsContext(t.Context(), []int64{id})
	require.NoError(t, err)
	assert.Nil(t, person)

	input.Emails = input.Emails[:1]
	person, created, err := f.Store.PromoteParticipantContext(t.Context(), id, nil, input)
	require.NoError(t, err)
	require.True(t, created)
	profile, err := f.Store.GetPersonProfileContext(t.Context(), person.ID)
	require.NoError(t, err)
	require.Len(t, profile.ContactPoints, 1)
	assert.Equal(t, "alex@example.org", profile.ContactPoints[0].OriginalValue)
}
