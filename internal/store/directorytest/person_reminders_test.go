package directorytest

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonReminderLifecycle(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	alex, _ := messagingPerson(t, st, "alex")
	person := alex.ID
	for _, in := range []store.PersonReminderInput{
		{PersonID: person, Title: " ", DueDate: "2026-10-20"},
		{PersonID: person, Title: "x", DueDate: "2026-02-30"},
		{PersonID: person, Title: strings.Repeat("x", 501), DueDate: "2026-10-20"},
	} {
		_, err := st.CreatePersonReminderContext(ctx, in)
		require.ErrorIs(t, err, store.ErrInvalidPersonReminder)
	}
	_, err := st.CreatePersonReminderContext(ctx, store.PersonReminderInput{PersonID: 999999, Title: "x", DueDate: "2026-10-20"})
	require.ErrorIs(t, err, store.ErrPersonNotFound)

	in := store.PersonReminderInput{PersonID: person, Title: "Send", DueDate: "2026-10-20", DryRun: true, SourceEntryID: new(int64(999))}
	_, err = st.CreatePersonReminderContext(ctx, in)
	require.ErrorIs(t, err, store.ErrDailyNoteEntryNotFound)
	in.SourceEntryID = nil
	preview, err := st.CreatePersonReminderContext(ctx, in)
	require.NoError(t, err)
	assert.Zero(t, preview.ID)
	empty, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{IncludeCompleted: true})
	require.NoError(t, err)
	assert.Empty(t, empty)
	in.DryRun = false
	created, err := st.CreatePersonReminderContext(ctx, in)
	require.NoError(t, err)
	assert.Equal(t, "2026-10-20", created.EffectiveDate)

	snoozed, err := st.SnoozePersonReminderContext(ctx, created.ID, "2026-10-27")
	require.NoError(t, err)
	assert.Equal(t, "2026-10-27", snoozed.EffectiveDate)

	unsnoozed, err := st.UpdatePersonReminderContext(ctx, created.ID, store.PersonReminderUpdate{SetSnoozedUntil: true})
	require.NoError(t, err)
	assert.Nil(t, unsnoozed.SnoozedUntil)
	assert.Equal(t, "2026-10-20", unsnoozed.EffectiveDate)
	_, err = st.SnoozePersonReminderContext(ctx, created.ID, "2026-10-27")
	require.NoError(t, err)

	due, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{DueOnOrBefore: "2026-10-21"})
	require.NoError(t, err)
	assert.Empty(t, due)

	_, err = st.CompletePersonReminderContext(ctx, created.ID)
	require.NoError(t, err)
	open, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{PersonID: person})
	require.NoError(t, err)
	assert.Empty(t, open)
	all, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{PersonID: person, IncludeCompleted: true})
	require.NoError(t, err)
	require.Len(t, all, 1)
	require.NotNil(t, all[0].CompletedAt)
	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE person_reminders SET completed_at = ? WHERE id = ?`), past, created.ID)
	require.NoError(t, err)
	again, err := st.CompletePersonReminderContext(ctx, created.ID)
	require.NoError(t, err)
	require.NotNil(t, again.CompletedAt)
	assert.True(t, past.Equal(*again.CompletedAt), "repeat completion changed timestamp to %v", again.CompletedAt)
	reopened, err := st.ReopenPersonReminderContext(ctx, created.ID)
	require.NoError(t, err)
	assert.Nil(t, reopened.CompletedAt)
	assert.Equal(t, "2026-10-27", reopened.EffectiveDate)

	second, err := st.CreatePersonReminderContext(ctx, in)
	require.NoError(t, err)
	rows, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{DueOnOrBefore: "2026-10-27"})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, second.ID, rows[0].ID)
	assert.Equal(t, created.ID, rows[1].ID)
	page, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{Limit: 1, Offset: 1})
	require.NoError(t, err)
	assert.Equal(t, rows[1:], page)
}

func TestPersonReminderFollowsMergeAndSurvivesEntryDelete(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	survivor, _ := messagingPerson(t, st, "alex")
	absorbed, peer := messagingPerson(t, st, "rowan")
	note, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Follow up"})
	require.NoError(t, err)
	input := store.PersonReminderInput{PersonID: absorbed.ID, Title: " Call ", DueDate: "2026-10-20", SourceEntryID: &note.ID}
	r, err := st.CreatePersonReminderContext(ctx, input)
	require.NoError(t, err)
	assert.Equal(t, "Call", r.Title)
	second, err := st.CreatePersonReminderContext(ctx, store.PersonReminderInput{
		PersonID: absorbed.ID, Title: "Send deck", DueDate: "2026-10-21"})
	require.NoError(t, err)
	merged, err := st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision,
		IdempotencyKey: "merge-reminder", Actor: "owner"})
	require.NoError(t, err)
	check := func(person int64, source *int64) {
		t.Helper()
		rows, err := st.ListPersonRemindersContext(ctx, store.PersonReminderFilter{PersonID: person})
		require.NoError(t, err)
		require.Len(t, rows, 2)
		assert.Equal(t, second.ID, rows[1].ID)
		assert.Equal(t, r.ID, rows[0].ID)
		assert.Equal(t, source, rows[0].SourceEntryID)
	}
	check(survivor.ID, &note.ID)
	split, err := st.SplitPersonMergeContext(ctx, store.PersonSplitRequest{
		SourcePersonID: survivor.ID, MergeID: merged.Merge.ID, ParticipantIDs: []int64{peer},
		ExpectedSourceRevision: merged.Person.Revision, IdempotencyKey: "reverse-reminder", Actor: "owner"})
	require.NoError(t, err)
	check(split.NewPerson.ID, &note.ID)
	require.NoError(t, st.DeleteDailyNoteEntryContext(ctx, note.ID))
	check(split.NewPerson.ID, nil)
}
