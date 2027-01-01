package directorytest

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestDailyNoteKindEditAndNewestFirst(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	alex, _ := messagingPerson(t, st, "alex")
	rowan, _ := messagingPerson(t, st, "rowan")
	in := store.DailyNoteEntryInput{LocalDate: "2026-10-12", Body: "Call notes", Kind: store.DailyNoteKindCall, PersonIDs: []int64{alex.ID}}
	first, err := st.CreateDailyNoteEntryContext(ctx, in)
	require.NoError(t, err)
	assert.Equal(t, store.DailyNoteKindCall, first.Kind)
	in.Kind = "fax"
	_, err = st.CreateDailyNoteEntryContext(ctx, in)
	require.ErrorIs(t, err, store.ErrInvalidDailyNoteKind)
	in.LocalDate, in.Kind, in.Body = "2026-10-13", "", fmt.Sprintf("Met @[Rowan Vale](person:%d)", rowan.ID)
	second, err := st.CreateDailyNoteEntryContext(ctx, in)
	require.NoError(t, err)
	assert.Equal(t, store.DailyNoteKindNote, second.Kind)
	assert.Equal(t, []int64{alex.ID, rowan.ID}, second.PersonIDs)
	in.Body = "Summary"
	third, err := st.CreateDailyNoteEntryContext(ctx, in)
	require.NoError(t, err)
	page, err := st.ListPersonNoteEntriesNewestFirstContext(ctx, alex.ID, 10, 0)
	require.NoError(t, err)
	assert.Equal(t, int64(3), page.TotalCount)
	assert.Equal(t, []store.DailyNoteEntry{*third, *second, *first}, page.Entries)
	assert.Equal(t, []store.NoteTarget{{ID: alex.ID, DisplayName: "Avery Example"}, {ID: rowan.ID, DisplayName: "Avery Example"}}, page.People)
	page, err = st.ListPersonNoteEntriesNewestFirstContext(ctx, alex.ID, 1, 0)
	require.NoError(t, err)
	assert.Equal(t, []store.NoteTarget{{ID: alex.ID, DisplayName: "Avery Example"}}, page.People)
	page, err = st.ListPersonNoteEntriesNewestFirstContext(ctx, alex.ID, 1, 4)
	require.NoError(t, err)
	assert.Equal(t, int64(3), page.TotalCount)
	assert.Empty(t, page.Entries)
	assert.Empty(t, page.People)
	_, err = st.ListPersonNoteEntriesNewestFirstContext(ctx, 999999, 1, 0)
	require.ErrorIs(t, err, store.ErrPersonNotFound)

	// SQLite's datetime('now') has second precision.
	_, err = st.DB().ExecContext(ctx, st.Rebind(
		"UPDATE daily_note_entries SET updated_at = '2000-01-01 00:00:00' WHERE id = ?"), second.ID)
	require.NoError(t, err)
	edited, err := st.UpdateDailyNoteEntryContext(ctx, second.ID, store.DailyNoteEntryUpdate{
		Body: new("Met Rowan"), Kind: new(store.DailyNoteKindMeeting), PersonIDs: []int64{alex.ID}})
	require.NoError(t, err)
	assert.Equal(t, []int64{alex.ID}, edited.PersonIDs)
	assert.Equal(t, store.DailyNoteKindMeeting, edited.Kind)
	assert.False(t, edited.UpdatedAt.Before(second.UpdatedAt))
	_, err = st.UpdateDailyNoteEntryContext(ctx, second.ID, store.DailyNoteEntryUpdate{
		Body: new("@[Ghost](person:999999)"), PersonIDs: []int64{rowan.ID}})
	require.ErrorIs(t, err, store.ErrPersonNotFound)
	page, err = st.ListPersonNoteEntriesNewestFirstContext(ctx, alex.ID, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, []store.DailyNoteEntry{*edited}, page.Entries)
	assert.Len(t, page.People, 1)

	linked, err := st.UpdateDailyNoteEntryContext(ctx, second.ID, store.DailyNoteEntryUpdate{
		Body: &second.Body, PersonIDs: []int64{},
	})
	require.NoError(t, err)
	assert.Equal(t, []int64{rowan.ID}, linked.PersonIDs)
}

func TestDailyNoteEditAfterMerge(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	survivor, _ := messagingPerson(t, st, "alex")
	absorbed, _ := messagingPerson(t, st, "rowan")
	body := fmt.Sprintf("Met @[Rowan Vale](person:%d)", absorbed.ID)
	entry, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: body})
	require.NoError(t, err)
	_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: survivor.ID, AbsorbedID: absorbed.ID,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision,
		IdempotencyKey: "merge-note", Actor: "owner"})
	require.NoError(t, err)
	edited, err := st.UpdateDailyNoteEntryContext(ctx, entry.ID, store.DailyNoteEntryUpdate{Body: new(body + " today")})
	require.NoError(t, err)
	assert.Equal(t, []int64{survivor.ID}, edited.PersonIDs)
}

func TestLegacyDailyNoteEntriesGetNoteKind(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	const date = "2026-10-13"
	_, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: date, Body: "Before migration"})
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, "ALTER TABLE daily_note_entries DROP COLUMN kind")
	require.NoError(t, err)
	require.NoError(t, st.InitSchemaContext(ctx))
	entries, err := st.ListDailyNoteEntriesContext(ctx, date, 1, 0)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, store.DailyNoteKindNote, entries[0].Kind)
}
