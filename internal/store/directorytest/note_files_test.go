package directorytest

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/packstore"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestNoteFilePackedLiveness(t *testing.T) {
	for _, first := range []string{"chat", "account", "note"} {
		t.Run(first, func(t *testing.T) {
			r := require.New(t)
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			src, err := st.GetOrCreateSource("slack", "T01:U01")
			r.NoError(err)
			conv, err := st.EnsureConversation(ctx, src.ID, "C01", "Meeting")
			r.NoError(err)
			msg, err := st.UpsertMessage(&store.Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: "C01:1", MessageType: "slack"})
			r.NoError(err)
			note, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Meeting"})
			r.NoError(err)
			discard, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Discard"})
			r.NoError(err)
			layout, catalog, m := testutil.NewPackMaintainer(t, st)
			var hash string
			for _, body := range []string{"discard one", "discard two", "shared"} {
				path, h, n, err := export.StoreAttachmentStream(ctx, layout.Root(), strings.NewReader(body), 100)
				r.NoError(err)
				entryID := discard.ID
				if body == "shared" {
					hash = h
					entryID = note.ID
					r.NoError(st.UpsertAttachment(ctx, msg, body+".txt", "text/plain", path, h, int(n)))
				}
				_, err = st.AddDailyNoteEntryFileContext(ctx, entryID, h, path, body+".txt", "text/plain", n)
				r.NoError(err)
			}
			_, err = m.Pack(ctx, packstore.PackOptions{})
			r.NoError(err)
			old, err := catalog.GetAttachmentPackEntry(ctx, hash)
			r.NoError(err)
			r.NotNil(old)
			r.NoError(st.DeleteDailyNoteEntryContext(ctx, discard.ID))
			purge := func() { r.NoError(st.PurgeChannelContext(ctx, src.ID, "C01")) }
			switch first {
			case "note":
				r.NoError(st.DeleteDailyNoteEntryContext(ctx, note.ID))
			case "account":
				_, _, err = st.RemoveSourceSerialized(ctx, src.ID)
				r.NoError(err)
			default:
				purge()
			}
			// Only one owner remains, so the other cannot mask a missing reference.
			hashes, err := catalog.ListReferencedBlobHashesContext(ctx)
			r.NoError(err)
			r.Contains(hashes, hash)
			repack := func() {
				_, err := m.Repack(ctx, packstore.RepackOptions{Now: time.Now().Add(48 * time.Hour), Selection: packstore.RepackSelection{MinDeadStored: 1}})
				r.NoError(err)
			}
			repack()
			current, err := catalog.GetAttachmentPackEntry(ctx, hash)
			r.NoError(err)
			r.NotNil(current)
			r.NotEqual(old.PackID, current.PackID)
			got, _, err := m.Store().ReadBounded(ctx, packstore.Hash(hash), 100)
			r.NoError(err)
			r.Equal("shared", string(got))
			if first == "note" {
				purge()
			} else {
				r.NoError(st.DeleteDailyNoteEntryContext(ctx, note.ID))
			}
			repack()
			loc, err := catalog.ResolveAttachmentBlobContext(ctx, hash)
			r.NoError(err)
			r.False(loc.Referenced)
		})
	}
}

func TestNoteFileReaders(t *testing.T) {
	ctx := t.Context()
	r := require.New(t)
	st := testutil.NewTestStore(t)
	person, _ := messagingPerson(t, st, "rowan")
	note, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Meeting", PersonIDs: []int64{person.ID}})
	r.NoError(err)
	r.Equal([]store.DailyNoteEntryFile{}, note.Files)
	h := strings.Repeat("ab", 32)
	file, err := st.AddDailyNoteEntryFileContext(ctx, note.ID, h, "ab/"+h, "plan.pdf", "application/pdf", 10)
	r.NoError(err)
	want := []store.DailyNoteEntryFile{*file}
	edited, err := st.UpdateDailyNoteEntryContext(ctx, note.ID, store.DailyNoteEntryUpdate{Body: new("Updated")})
	r.NoError(err)
	r.Equal(want, edited.Files)
	page, err := st.ListPersonNoteEntriesNewestFirstContext(ctx, person.ID, 10, 0)
	r.NoError(err)
	r.Len(page.Entries, 1)
	r.Equal(want, page.Entries[0].Files)
	entries, err := st.ListDailyNoteEntriesContext(ctx, note.LocalDate, 10, 0)
	r.NoError(err)
	r.Len(entries, 1)
	r.Equal(want, entries[0].Files)
	r.NoError(st.DeleteDailyNoteEntryContext(ctx, note.ID))
	_, _, err = st.GetDailyNoteEntryFileContext(ctx, file.ID)
	r.ErrorIs(err, sql.ErrNoRows)
}
