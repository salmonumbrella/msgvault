//go:build linux || darwin

package importer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emlx"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/email"
)

// countIngests wraps the production ingestion and counts its calls.
func countIngests(opts EmlxImportOptions, calls *int) emlxImportIO {
	io := defaultEmlxImportIO(opts)
	ingest := io.ingest
	io.ingest = func(
		ctx context.Context, s *store.Store, sid int64, identifier, dest string, labels []int64,
		target, hash string, raw []byte, date time.Time, log *slog.Logger, draft bool,
	) error {
		*calls++
		return ingest(ctx, s, sid, identifier, dest, labels, target, hash, raw, date, log, draft)
	}
	return io
}

func TestImportEmlxUnchangedFileRestoresRemovedLabel(t *testing.T) {
	r, a := require.New(t), assert.New(t)
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Inbox.mbox")
	raw := email.NewMessage().From("sender@example.test").Header("Message-ID", "<label@example.test>").
		Body("synthetic label").Bytes()
	mkMailboxDir(t, root, map[string][]byte{"1.emlx": raw})
	opts := EmlxImportOptions{Identifier: "owner@example.test"}
	_, err := ImportEmlxDir(t.Context(), st, root, opts)
	r.NoError(err)
	_, err = st.DB().ExecContext(t.Context(), `DELETE FROM message_labels`)
	r.NoError(err)

	warm, err := ImportEmlxDir(t.Context(), st, root, opts)
	r.NoError(err)
	a.Equal(int64(1), warm.FilesUnchanged)
	var labels int
	r.NoError(st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM message_labels`).Scan(&labels))
	a.Equal(1, labels, "the mailbox label returns without reading the file")
}

func TestImportEmlxFullReconcileIngestsSharedMessageOnce(t *testing.T) {
	r, a := require.New(t), assert.New(t)
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	raw := email.NewMessage().From("sender@example.test").Header("Message-ID", "<shared@example.test>").
		Body("synthetic shared").Bytes()
	mkMailboxDir(t, filepath.Join(root, "A.mbox"), map[string][]byte{"1.emlx": raw})
	mkMailboxDir(t, filepath.Join(root, "B.mbox"), map[string][]byte{"1.emlx": raw})
	opts := EmlxImportOptions{Identifier: "owner@example.test"}
	first, err := ImportEmlxDir(t.Context(), st, root, opts)
	r.NoError(err)
	r.Equal(int64(1), first.MessagesAdded)

	opts.FullReconcile = true
	var ingests int
	reconciled, err := importEmlxDir(t.Context(), st, root, opts, countIngests(opts, &ingests))
	r.NoError(err)
	a.Equal(1, ingests, "one run completes a shared message once")
	a.Equal(int64(1), reconciled.MessagesUpdated)
	a.Equal(int64(1), reconciled.MessagesSkipped)
	a.Equal(2, countEmlxLedgerEntries(t, st, first.SourceID, "emlx-occurrence", "imported"))

	// A later reconciliation is a new run, so it completes the message again.
	ingests = 0
	_, err = importEmlxDir(t.Context(), st, root, opts, countIngests(opts, &ingests))
	r.NoError(err)
	a.Equal(1, ingests)
}

func TestImportEmlxCancellationIsNotAnError(t *testing.T) {
	r, a := require.New(t), assert.New(t)
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Inbox.mbox")
	raw := email.NewMessage().From("sender@example.test").Body("synthetic cancel").Bytes()
	mkMailboxDir(t, root, map[string][]byte{"1.emlx": raw})
	opts := EmlxImportOptions{Identifier: "owner@example.test"}
	ctx, cancel := context.WithCancel(t.Context())
	io := defaultEmlxImportIO(opts)
	io.ingest = func(
		context.Context, *store.Store, int64, string, string, []int64, string, string, []byte, time.Time,
		*slog.Logger, bool,
	) error {
		cancel()
		return context.Canceled
	}
	summary, err := importEmlxDir(ctx, st, root, opts, io)
	r.ErrorIs(err, context.Canceled)
	a.Zero(summary.Errors)
	a.False(summary.HardErrors)
}

func TestIsEmlxRetryable(t *testing.T) {
	database := errors.New("database is locked")
	file := emlxRetryable(errors.New("permission denied"))
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"plain error", database, false},
		{"retryable", file, true},
		{"wrapped retryable", fmt.Errorf("occurrence: %w", file), true},
		{"joined retryable", errors.Join(file, emlxRetryable(errors.New("index"))), true},
		{"retryable joined with database failure", errors.Join(file, database), false},
		{"wrapped mixed join", fmt.Errorf("occurrence: %w", errors.Join(database, file)), false},
		{"empty join", errors.Join(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, isEmlxRetryable(tc.err))
		})
	}
}

func TestImportEmlxLabelFailureFailsRun(t *testing.T) {
	r, a := require.New(t), assert.New(t)
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Inbox.mbox")
	mkMailboxDir(t, root, map[string][]byte{"1.emlx": email.NewMessage().From("sender@example.test").Body("label").Bytes()})
	_, err := st.DB().ExecContext(t.Context(), `CREATE TRIGGER block_labels BEFORE INSERT ON labels
 BEGIN SELECT RAISE(ABORT, 'synthetic label failure'); END`)
	r.NoError(err)
	summary, err := ImportEmlxDir(t.Context(), st, root, EmlxImportOptions{Identifier: "owner@example.test"})
	r.NoError(err)
	a.True(summary.HardErrors, "a mailbox skipped by a database failure must fail the run")
	var status string
	r.NoError(st.DB().QueryRowContext(t.Context(), `SELECT status FROM sync_runs ORDER BY id DESC LIMIT 1`).Scan(&status))
	a.Equal(store.SyncStatusFailed, status)
}

func TestImportEmlxSkipsFileWithoutContent(t *testing.T) {
	r, a := require.New(t), assert.New(t)
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Inbox.mbox")
	mkMailboxDir(t, root, map[string][]byte{
		"2.emlx": email.NewMessage().From("sender@example.test").Body("synthetic valid").Bytes(),
	})
	r.NoError(os.WriteFile(filepath.Join(root, "Messages", "1.emlx"), []byte("0\n"), 0600))
	for range 2 {
		summary, err := ImportEmlxDir(t.Context(), st, root, EmlxImportOptions{Identifier: "owner@example.test"})
		r.NoError(err)
		a.False(summary.HardErrors)
		a.Zero(summary.Errors, "an empty file has nothing to archive")
		var status string
		r.NoError(st.DB().QueryRowContext(t.Context(), `SELECT status FROM sync_runs ORDER BY id DESC LIMIT 1`).Scan(&status))
		a.Equal(store.SyncStatusCompleted, status)
	}
	var messages int
	r.NoError(st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages`).Scan(&messages))
	a.Equal(1, messages)
}

func TestImportEmlxDraftReceiptUpgrade(t *testing.T) {
	r := require.New(t)
	st, tmp := openTestStore(t)
	root := filepath.Join(tmp, "Mail")
	dir := filepath.Join(root, "DRAFT.mbox", "Messages")
	r.NoError(os.MkdirAll(dir, 0700))
	write := func(i, flags int) {
		t.Helper()
		raw := email.NewMessage().From("me@example.com").Subject(fmt.Sprintf("message %d", i)).Body("Hello").Bytes()
		data := fmt.Sprintf("%d\n%s<?xml version=\"1.0\"?><plist version=\"1.0\"><dict><key>flags</key><integer>%d</integer></dict></plist>", len(raw), raw, flags)
		r.NoError(os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.emlx", i+1)), []byte(data), 0600))
	}
	write(0, 65)
	write(1, 1)
	opts := EmlxImportOptions{Identifier: "me@example.com"}
	first, err := ImportEmlxDir(t.Context(), st, root, opts)
	r.NoError(err)
	r.Equal(int64(2), first.MessagesAdded)
	checkDraft := func() {
		t.Helper()
		var subjects string
		r.NoError(st.DB().QueryRowContext(t.Context(), `SELECT group_concat(subject) FROM messages WHERE is_sent=FALSE`).Scan(&subjects))
		assert.Equal(t, "message 0", subjects)
	}
	checkDraft()
	_, err = st.DB().ExecContext(t.Context(), `UPDATE messages SET is_sent=TRUE`)
	r.NoError(err)
	fingerprint, eligible, err := emlx.Fingerprint(t.Context(), filepath.Join(dir, "1.emlx"))
	r.NoError(err)
	r.True(eligible)
	old := emlxDigest(fmt.Sprintf("1:%s:DRAFT:%d", fingerprint, defaultMaxEmlxBytes))
	res, err := st.DB().ExecContext(t.Context(), `UPDATE source_import_items SET checksum=json_set(checksum,'$.signature',?)
		WHERE provider='emlx-occurrence' AND name LIKE '%/1.emlx'`, old)
	r.NoError(err)
	n, err := res.RowsAffected()
	r.NoError(err)
	r.Equal(int64(1), n)
	var ingests int
	_, err = importEmlxDir(t.Context(), st, root, opts, countIngests(opts, &ingests))
	r.NoError(err)
	assert.Zero(t, ingests)
	checkDraft()
	warm, err := ImportEmlxDir(t.Context(), st, root, opts)
	r.NoError(err)
	assert.Equal(t, int64(2), warm.FilesUnchanged)

	// A lone new file goes through importCold.
	write(2, 64)
	single, err := ImportEmlxDir(t.Context(), st, root, opts)
	r.NoError(err)
	r.Equal(int64(1), single.MessagesAdded)
	var unsent bool
	r.NoError(st.DB().QueryRowContext(t.Context(), "SELECT is_sent IS FALSE FROM messages WHERE subject='message 2'").Scan(&unsent))
	assert.True(t, unsent)
}
