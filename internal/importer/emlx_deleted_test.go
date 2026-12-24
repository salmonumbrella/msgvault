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
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/email"
)

func writeFlaggedEmlx(t *testing.T, root, name, subject string, flags int) string {
	t.Helper()
	raw := email.NewMessage().From("alice@example.com").Subject(subject).Body("Hello").Bytes()
	return writeEmlxWithFlags(t, filepath.Join(root, "Inbox.mbox", "Messages"), name, raw, flags)
}

func writeEmlxWithFlags(t *testing.T, dir, name string, raw []byte, flags int) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(dir, 0700))
	data := fmt.Sprintf("%d\n%s<plist><dict><key>flags</key><integer>%d</integer></dict></plist>", len(raw), raw, flags)
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(data), 0600))
	return path
}

func emlxDeletedAt(t *testing.T, st *store.Store, subject string) sql.NullString {
	t.Helper()
	var date sql.NullString
	require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind("SELECT deleted_from_source_at FROM messages WHERE subject = ?"), subject).Scan(&date))
	return date
}

func TestImportEmlxMarksMailDeletedInAppleMail(t *testing.T) {
	st, tmp := testutil.NewTestStore(t), t.TempDir()
	root := filepath.Join(tmp, "Mail")
	writeFlaggedEmlx(t, root, "1.emlx", "Live", 1)
	writeFlaggedEmlx(t, root, "2.emlx", "Deleted", 3)
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	summary, err := ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.Equal(t, int64(2), summary.MessagesAdded)
	assert.False(t, emlxDeletedAt(t, st, "Live").Valid)
	assert.True(t, emlxDeletedAt(t, st, "Deleted").Valid)
}

func TestImportEmlxDeletedCopies(t *testing.T) {
	for _, tc := range []struct {
		name          string
		first, second int
		deleted       bool
	}{
		{"live last", 3, 1, false},
		{"both deleted", 2, 3, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, tmp := testutil.NewTestStore(t), t.TempDir()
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
	for _, tc := range []struct {
		name          string
		first, second int
	}{
		{"live first", 1, 3},
		{"live last", 3, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, tmp := testutil.NewTestStore(t), t.TempDir()
			opts := EmlxImportOptions{Identifier: "alice@example.com"}
			for i, flags := range []int{tc.first, tc.second} {
				root := filepath.Join(tmp, []string{"First", "Second"}[i])
				writeFlaggedEmlx(t, root, "1.emlx", "Shared", flags)
				summary, err := ImportEmlxDir(t.Context(), st, root, opts)
				require.NoError(t, err)
				assert.Equal(t, int64(1-i), summary.MessagesAdded)
				assert.Equal(t, i == 0 && flags == 3, emlxDeletedAt(t, st, "Shared").Valid)
			}
		})
	}
}

func TestImportEmlxDeletedLiveCopyAppears(t *testing.T) {
	for _, tc := range []struct {
		name             string
		full, unreadable bool
	}{
		{"new mailbox", false, false},
		{"full reconcile", true, false},
		{"unreadable", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, tmp := testutil.NewTestStore(t), t.TempDir()
			root := filepath.Join(tmp, "Mail")
			archive := filepath.Join(root, "Archive")
			opts := EmlxImportOptions{Identifier: "alice@example.com"}
			writeFlaggedEmlx(t, root, "1.emlx", "Shared", 3)
			writeFlaggedEmlx(t, root, "9.emlx", "Other", 3)
			var path string
			if tc.unreadable {
				path = writeFlaggedEmlx(t, archive, "2.emlx", "Shared", 1)
				require.NoError(t, os.Chmod(path, 0))
				if _, err := os.ReadFile(path); err == nil {
					t.Skip("requires a user subject to filesystem permissions")
				}
			}
			summary, err := ImportEmlxDir(t.Context(), st, root, opts)
			require.NoError(t, err)
			require.True(t, emlxDeletedAt(t, st, "Shared").Valid)
			if tc.unreadable {
				require.Positive(t, summary.Errors)
				require.NoError(t, os.Chmod(path, 0600))
			} else {
				writeFlaggedEmlx(t, archive, "2.emlx", "Shared", 1)
			}
			opts.FullReconcile = tc.full
			for range 2 {
				summary, err = ImportEmlxDir(t.Context(), st, root, opts)
				require.NoError(t, err)
				if opts.FullReconcile {
					assert.Zero(t, summary.FilesUnchanged)
				}
				require.False(t, emlxDeletedAt(t, st, "Shared").Valid)
				assert.True(t, emlxDeletedAt(t, st, "Other").Valid)
				opts.FullReconcile = false
			}
		})
	}
}

func TestImportEmlxDeletedFlagChanges(t *testing.T) {
	st, tmp := testutil.NewTestStore(t), t.TempDir()
	root := filepath.Join(tmp, "Mail")
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	for _, flags := range []int{1, 15, 1} {
		writeFlaggedEmlx(t, root, "1.emlx", "Changed", flags)
		_, err := ImportEmlxDir(t.Context(), st, root, opts)
		require.NoError(t, err)
		assert.Equal(t, flags == 15, emlxDeletedAt(t, st, "Changed").Valid)
	}
}

func TestImportEmlxDeletedAfterRemoval(t *testing.T) {
	for _, tc := range []struct {
		name                string
		undo, removeFlagged bool
	}{
		{"live removed", false, false},
		{"both removed", false, true},
		{"undo after erase", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, tmp := testutil.NewTestStore(t), t.TempDir()
			root := filepath.Join(tmp, "Mail")
			opts := EmlxImportOptions{Identifier: "alice@example.com"}
			live := writeFlaggedEmlx(t, root, "1.emlx", "Shared", 1)
			subject := "Shared"
			if tc.undo {
				subject = "Erased"
			}
			flagged := writeFlaggedEmlx(t, root, "2.emlx", subject, 3)
			summary, err := ImportEmlxDir(t.Context(), st, root, opts)
			require.NoError(t, err)
			if !tc.undo {
				require.Equal(t, int64(1), summary.MessagesAdded)
			}
			require.Equal(t, tc.undo, emlxDeletedAt(t, st, subject).Valid)
			if tc.removeFlagged {
				require.NoError(t, os.Remove(flagged))
			}
			if tc.undo {
				_, err = st.DB().ExecContext(t.Context(), "UPDATE messages SET deleted_from_source_at=NULL WHERE subject = 'Erased'")
				require.NoError(t, err)
			} else {
				require.NoError(t, os.Remove(live))
			}
			_, err = ImportEmlxDir(t.Context(), st, root, opts)
			require.NoError(t, err)
			assert.False(t, emlxDeletedAt(t, st, subject).Valid)
		})
	}
}

func TestImportEmlxPreservesOwnerDeletion(t *testing.T) {
	st, tmp := testutil.NewTestStore(t), t.TempDir()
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
	st, tmp := testutil.NewTestStore(t), t.TempDir()
	root := filepath.Join(tmp, "Mail")
	opts := EmlxImportOptions{Identifier: "alice@example.com"}
	writeFlaggedEmlx(t, root, "1.emlx", "Deleted", 3)
	first, err := ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.True(t, emlxDeletedAt(t, st, "Deleted").Valid)
	_, err = st.DB().ExecContext(t.Context(), "UPDATE messages SET deleted_from_source_at=NULL WHERE subject = 'Deleted'")
	require.NoError(t, err)
	// A failed reread leaves the previous flag in a pending receipt.
	opts.MaxMessageBytes = 1
	_, err = ImportEmlxDir(t.Context(), st, root, opts)
	require.NoError(t, err)
	require.Equal(t, 1, countEmlxLedgerEntries(t, st, first.SourceID, "emlx-occurrence", "pending"))
	assert.False(t, emlxDeletedAt(t, st, "Deleted").Valid)
}
