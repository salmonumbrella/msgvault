package store

import (
	"context"
	"fmt"
	"testing"

	"go.kenn.io/msgvault/internal/vcard"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func importNames(n int) PersonImportInput {
	in := PersonImportInput{Format: "google_csv", FileName: "contacts.csv", ContentSHA256: vcard.ContentHash([]byte("synthetic contacts"))}
	for i := 1; i <= n; i++ {
		in.Entries = append(in.Entries, PersonImportEntryInput{Ordinal: i, Details: []vcard.CardDetail{{Kind: vcard.DetailFullName, Value: fmt.Sprintf("Example %d", i)}}})
	}
	return in
}

func TestPersonImportInterrupted(t *testing.T) {
	st := openTransactionTestStore(t)
	in := importNames(101)
	in.Receipt = "first-preview"
	in.Unread = []vcard.UnreadDetail{{Property: "PHOTO", Reason: vcard.UnreadUnsupported}}
	in.Entries[0].Details = append(in.Entries[0].Details, vcard.CardDetail{Kind: vcard.DetailNote, Value: "First note"})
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
	require.Equal(t, "complete", report.Status)
	assert.Equal(t, PersonImportCounts{Matched: 100, Created: 1}, report.Counts)
	assert.Equal(t, []PersonImportLeftOut{{"PHOTO", "unsupported", 1}}, report.LeftOut)
	replay, err := st.ImportPeopleContext(t.Context(), in, false)
	require.NoError(t, err)
	assert.Equal(t, report, replay)
}

func TestPersonImportSharedPhoneIsAtomic(t *testing.T) {
	st := openTransactionTestStore(t)
	ctx := t.Context()
	phone := "+12025550100"
	pid, err := st.EnsureParticipantByPhone(ctx, phone, "Family", "imessage")
	require.NoError(t, err)
	in := importNames(102)
	for _, i := range []int{0, 100, 101} {
		in.Entries[i].Details = append(in.Entries[i].Details, vcard.CardDetail{Kind: vcard.DetailPhone, Value: phone})
	}
	calls := 0
	st.personImportAfterBatchHook = func() {
		calls++
		st.AttachSavedContacts(ctx)
		people, err := st.ListPersonsContext(ctx)
		require.NoError(t, err)
		if calls == 1 {
			assert.Len(t, people, 3)
		}
		for _, p := range people {
			assert.NotContains(t, p.ParticipantIDs, pid)
		}
	}
	r, err := st.ImportPeopleContext(ctx, in, false)
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
	assert.Equal(t, PersonImportCounts{Created: 100, Review: 2}, r.Counts)
	pairs, err := st.ListIdentityMatchCandidatesContext(ctx, []IdentityMatchState{IdentityMatchStateCandidate}, 10, 0)
	require.NoError(t, err)
	// The import lists both new contacts against the phone's owner; the scan
	// after it then pairs those two, who share the phone as well.
	require.Len(t, pairs, 3)
	assert.Equal(t, pairs[0].LeftID, pairs[1].LeftID)
	assert.Equal(t, []int64{pairs[0].RightID, pairs[1].RightID}, []int64{pairs[2].LeftID, pairs[2].RightID})
}

func TestPersonImportAmbiguousOrganization(t *testing.T) {
	st := openTransactionTestStore(t)
	createPersonFactOrganization(t, st, "Shared Company", "first.example.com")
	createPersonFactOrganization(t, st, "Shared Company", "second.example.com")
	in := importNames(1)
	in.Entries[0].Details = append(in.Entries[0].Details, vcard.CardDetail{Kind: vcard.DetailJob, Job: &vcard.Job{Organization: "Shared Company", Title: "Engineer"}})
	r, err := st.ImportPeopleContext(t.Context(), in, false)
	require.NoError(t, err)
	assert.Equal(t, 1, r.Counts.Created)
	assert.Empty(t, r.Entries)
	assert.Equal(t, []PersonImportLeftOut{{"job", "ambiguous", 1}}, r.LeftOut)
}

func TestPersonImportRepeatSQLitePlan(t *testing.T) {
	st := openTestStore(t)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	plan := explainPlan(t, st, previousImportOwnerSQL, "hash", "vcard", 1)
	assert.Contains(t, plan, "SEARCH e ", plan)
	assert.Contains(t, plan, "import_id=? AND ordinal=?", plan)
}
