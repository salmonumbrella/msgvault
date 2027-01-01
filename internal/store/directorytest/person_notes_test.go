package directorytest

import (
	"fmt"
	"testing"
	"time"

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

	past := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE daily_note_entries SET updated_at = ? WHERE id = ?"), past, second.ID)
	require.NoError(t, err)
	edited, err := st.UpdateDailyNoteEntryContext(ctx, second.ID, store.DailyNoteEntryUpdate{
		Body: new("Met Rowan"), Kind: new(store.DailyNoteKindMeeting), PersonIDs: []int64{alex.ID}})
	require.NoError(t, err)
	assert.Equal(t, []int64{alex.ID}, edited.PersonIDs)
	assert.Equal(t, store.DailyNoteKindMeeting, edited.Kind)
	assert.Equal(t, second.CreatedAt, edited.CreatedAt)
	assert.Greater(t, edited.UpdatedAt, past)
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
	_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: alex.ID, AbsorbedID: rowan.ID,
		ExpectedSurvivorRevision: alex.Revision, ExpectedAbsorbedRevision: rowan.Revision,
		IdempotencyKey: "merge-note", Actor: "owner"})
	require.NoError(t, err)
	edited, err = st.UpdateDailyNoteEntryContext(ctx, linked.ID, store.DailyNoteEntryUpdate{Body: new(linked.Body + " today")})
	require.NoError(t, err)
	assert.Equal(t, []int64{alex.ID}, edited.PersonIDs)
}

func TestDailyNoteLinkTitles(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	entry, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "https://example.com"})
	require.NoError(t, err)
	titles := map[string]string{entry.Body: "Garden"}
	require.NoError(t, st.SetDailyNoteLinkTitlesContext(ctx, entry.ID, entry.Body, titles))
	entries, err := st.ListDailyNoteEntriesContext(ctx, entry.LocalDate, 1, 0)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, entry.UpdatedAt, entries[0].UpdatedAt)
	_, err = st.UpdateDailyNoteEntryContext(ctx, entry.ID, store.DailyNoteEntryUpdate{Body: &entry.Body})
	require.NoError(t, err)
	got, err := st.DailyNoteLinkTitlesContext(ctx, []int64{entry.ID})
	require.NoError(t, err)
	assert.Equal(t, titles, got[entry.ID])
	_, err = st.UpdateDailyNoteEntryContext(ctx, entry.ID, store.DailyNoteEntryUpdate{Body: new("Edited")})
	require.NoError(t, err)
	require.NoError(t, st.SetDailyNoteLinkTitlesContext(ctx, entry.ID, entry.Body, titles))
	got, err = st.DailyNoteLinkTitlesContext(ctx, []int64{entry.ID})
	require.NoError(t, err)
	assert.Empty(t, got[entry.ID])
}

func TestLegacyDailyNoteEntriesGetNoteKind(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	const date = "2026-10-13"
	_, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: date, Body: "Before migration"})
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, "ALTER TABLE daily_note_entries DROP COLUMN kind")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, "ALTER TABLE daily_note_entries DROP COLUMN link_titles")
	require.NoError(t, err)
	require.NoError(t, st.InitSchemaContext(ctx))
	entries, err := st.ListDailyNoteEntriesContext(ctx, date, 1, 0)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, store.DailyNoteKindNote, entries[0].Kind)
	got, err := st.DailyNoteLinkTitlesContext(ctx, []int64{entries[0].ID})
	require.NoError(t, err)
	assert.Empty(t, got[entries[0].ID])
}
