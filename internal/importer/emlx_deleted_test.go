package importer

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/email"
)

func writeFlaggedEmlx(t *testing.T, root, name, subject string, flags int) {
	t.Helper()
	dir := filepath.Join(root, "Inbox.mbox", "Messages")
	require.NoError(t, os.MkdirAll(dir, 0700))
	raw := email.NewMessage().From("alice@example.com").Subject(subject).Body("Hello").Bytes()
	data := fmt.Sprintf("%d\n%s<plist><dict><key>flags</key><integer>%d</integer></dict></plist>", len(raw), raw, flags)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0600))
}

func emlxDeletedAt(t *testing.T, st *store.Store, subject string) sql.NullString {
	t.Helper()
	var date sql.NullString
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT deleted_from_source_at FROM messages WHERE subject = ?", subject).Scan(&date))
	return date
}

func TestImportEmlxMarksMailDeletedInAppleMail(t *testing.T) {
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	writeFlaggedEmlx(t, root, "1.emlx", "Live", 1)
	writeFlaggedEmlx(t, root, "2.emlx", "Deleted", 3)
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	summary, err := ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.Equal(t, int64(2), summary.MessagesAdded)
	assert.False(t, emlxDeletedAt(t, st, "Live").Valid)
	date := emlxDeletedAt(t, st, "Deleted")
	require.True(t, date.Valid)
	_, err = ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	assert.Equal(t, date, emlxDeletedAt(t, st, "Deleted"))
}

func TestImportEmlxDeletedCopies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second int
		deleted       bool
	}{
		{"live first", 1, 3, false},
		{"live last", 3, 1, false},
		{"both deleted", 2, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, tmp := openTestStore(t)
			root := filepath.Join(tmp, "Mail")
			writeFlaggedEmlx(t, root, "1.emlx", "Shared", tc.first)
			writeFlaggedEmlx(t, root, "2.emlx", "Shared", tc.second)
			opts := EmlxImportOptions{Identifier: "alice@example.com"}
			summary, err := ImportEmlxDir(t.Context(), st, root, opts)
			require.NoError(t, err)
			require.Equal(t, int64(1), summary.MessagesAdded)
			assert.Equal(t, tc.deleted, emlxDeletedAt(t, st, "Shared").Valid)
		})
	}
}

func TestImportEmlxDeletedAcrossRoots(t *testing.T) {
	st, tmp := openTestStore(t)
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	live := filepath.Join(tmp, "First")
	writeFlaggedEmlx(t, live, "1.emlx", "Shared", 1)
	_, err := ImportEmlxDir(t.Context(), st, live, opts)
	require.NoError(t, err)
	other := filepath.Join(tmp, "Second")
	writeFlaggedEmlx(t, other, "2.emlx", "Shared", 3)
	_, err = ImportEmlxDir(t.Context(), st, other, opts)
	require.NoError(t, err)
	assert.False(t, emlxDeletedAt(t, st, "Shared").Valid)
}

func TestImportEmlxDeletedFlagChanges(t *testing.T) {
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	for _, flags := range []int{1, 15, 1} {
		writeFlaggedEmlx(t, root, "1.emlx", "Changed", flags)
		_, err := ImportEmlxDir(t.Context(), st, root, opts)
		require.NoError(t, err)
		assert.Equal(t, flags == 15, emlxDeletedAt(t, st, "Changed").Valid)
	}
}

func TestImportEmlxDeletedAfterLiveCopyVanishes(t *testing.T) {
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	writeFlaggedEmlx(t, root, "1.emlx", "Shared", 1)
	writeFlaggedEmlx(t, root, "2.emlx", "Shared", 3)
	_, err := ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.False(t, emlxDeletedAt(t, st, "Shared").Valid)
	require.NoError(t, os.Remove(filepath.Join(root, "Inbox.mbox", "Messages", "1.emlx")))
	_, err = ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	assert.True(t, emlxDeletedAt(t, st, "Shared").Valid)
}

func TestImportEmlxPreservesOwnerDeletion(t *testing.T) {
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	writeFlaggedEmlx(t, root, "1.emlx", "Live", 1)
	_, err := ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(t.Context(), "UPDATE messages SET deleted_from_source_at = '2020-01-01 00:00:00'")
	require.NoError(t, err)
	date := emlxDeletedAt(t, st, "Live")
	require.True(t, date.Valid)
	for _, full := range []bool{false, true} {
		opts.FullReconcile = full
		_, err = ImportEmlxDir(t.Context(), st, root, opts)
		require.NoError(t, err)
		assert.Equal(t, date, emlxDeletedAt(t, st, "Live"))
	}
}

func TestImportEmlxPendingDeletedReceipt(t *testing.T) {
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	writeFlaggedEmlx(t, root, "1.emlx", "Deleted", 3)
	first, err := ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.True(t, emlxDeletedAt(t, st, "Deleted").Valid)
	_, err = st.DB().ExecContext(t.Context(), "UPDATE messages SET deleted_from_source_at=NULL")
	require.NoError(t, err)
	// A failed reread leaves the previous flag in a pending receipt.
	opts.MaxMessageBytes = 1
	_, err = ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.Equal(t, 1, countEmlxLedgerEntries(t, st, first.SourceID, "emlx-occurrence", "pending"))
	assert.False(t, emlxDeletedAt(t, st, "Deleted").Valid)
}
