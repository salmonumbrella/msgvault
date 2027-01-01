package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func importNames(n int) PersonImportInput {
	in := PersonImportInput{Format: "google_csv", FileName: "contacts.csv"}
	for i := 1; i <= n; i++ {
		in.Entries = append(in.Entries, PersonImportEntryInput{Ordinal: i, ExternalKey: fmt.Sprintf("key-%d", i), Person: PersonCreateInput{Name: fmt.Sprintf("Example %d", i)}})
	}
	return in
}

func TestPersonImportInterrupted(t *testing.T) {
	st := openTransactionTestStore(t)
	in := importNames(250)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	st.personImportAfterBatchHook = cancel
	_, err := st.ImportPeopleContext(ctx, in, false)
	require.ErrorIs(t, err, context.Canceled)
	st.personImportAfterBatchHook = nil
	list, err := st.ListPersonImportsContext(t.Context())
	require.NoError(t, err)
	require.Len(t, list, 1)
	assert.Equal(t, "interrupted", list[0].Status)
	assert.Nil(t, list[0].FinishedAt)
	assert.Equal(t, 100, list[0].Counts.Created)
	report, err := st.ImportPeopleContext(t.Context(), in, false)
	require.NoError(t, err)
	assert.Equal(t, PersonImportCounts{Matched: 100, Created: 150}, report.Counts)
}

func TestPersonImportSharedPhoneIsAtomic(t *testing.T) {
	st := openTransactionTestStore(t)
	ctx := t.Context()
	phone := "+12025550100"
	pid, err := st.EnsureParticipantByPhone(ctx, phone, "Family", "imessage")
	require.NoError(t, err)
	in := importNames(102)
	for _, i := range []int{0, 101} {
		in.Entries[i].Person.Phones = []PersonCreateContact{{Value: phone}}
	}
	calls := 0
	st.personImportAfterBatchHook = func() {
		calls++
		st.AttachSavedContacts(ctx)
		people, err := st.ListPersonsContext(ctx)
		require.NoError(t, err)
		if calls == 1 {
			assert.Len(t, people, 2)
		}
		for _, p := range people {
			assert.NotContains(t, p.ParticipantIDs, pid)
		}
	}
	r, err := st.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
	assert.Equal(t, PersonImportCounts{Created: 101, Review: 1}, r.Counts)
}

func TestPersonImportAmbiguousOrganization(t *testing.T) {
	st := openTransactionTestStore(t)
	createPersonFactOrganization(t, st, "Shared Company", "first.example.com")
	createPersonFactOrganization(t, st, "Shared Company", "second.example.com")
	in := importNames(1)
	in.Entries[0].Person.Org = "Shared Company"
	in.Entries[0].Person.Title = "Engineer"
	r, err := st.ImportPeopleContext(t.Context(), in, false)
	require.NoError(t, err)
	assert.Equal(t, 1, r.Counts.Created)
	require.Len(t, r.Entries, 1)
	assert.Equal(t, []string{"Shared Company", "Engineer"}, r.Entries[0].Unapplied)
}
