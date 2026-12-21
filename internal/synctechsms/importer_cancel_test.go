package synctechsms

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

// Ctrl-C after a message commits leaves that message in its conversation.
// The failed import must still refresh the conversation's statistics, or the
// conversation keeps a message_count of zero.
// Not parallel: it replaces the process-wide slog default and SQL log options.
func TestImportPathCancelAfterMessageCommitRecomputesStats(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	f := storetest.New(t)
	dir := t.TempDir()
	// Cancel after the first file commits, with another file still to read.
	const records = `<smses count="2">
  <sms address="+15551234567" date="1717214400000" type="1" body="first" contact_name="Alice" />
  <sms address="+15551234567" date="1717214401000" type="2" body="second" contact_name="Alice" />
</smses>`
	writeFile(t, filepath.Join(dir, "messages.xml"), records)
	writeFile(t, filepath.Join(dir, "messages2.xml"), records)

	queryCtx := context.WithoutCancel(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var count int
		require.NoError(f.Store.DB().QueryRowContext(queryCtx, `SELECT COUNT(*) FROM messages`).Scan(&count))
		return count > 0
	})

	imp := NewImporter(f.Store, ImportOptions{OwnerPhone: "+15550000001", IncludeSMS: true})
	summary, err := imp.ImportPath(ctx, dir)
	require.ErrorIs(err, context.Canceled)
	require.True(canceled(), "the cancel must land after the message commits")

	var messageCount int
	require.NoError(f.Store.DB().QueryRowContext(t.Context(),
		`SELECT COALESCE(MAX(message_count), 0) FROM conversations`).Scan(&messageCount))
	assert.Equal(2, summary.SMSImported)
	assert.Len(summary.MessageIDs, 2)
	assert.Equal(2, messageCount, "conversation message_count")
	var status string
	require.NoError(f.Store.DB().QueryRowContext(t.Context(), `SELECT status FROM sync_runs`).Scan(&status))
	assert.Equal(store.SyncStatusFailed, status)
	var rawCount int
	require.NoError(f.Store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM message_raw`).Scan(&rawCount))
	require.Equal(2, rawCount)
	summary, err = imp.ImportPath(t.Context(), dir)
	require.NoError(err)
	assert.Zero(summary.SMSImported)
}

// Ctrl-C right after an SMS's last recipient row commits must not leave
// that saved message out of full-text search while the import reports
// success.
// Not parallel: it replaces the process-wide slog default and SQL log options.
func TestImportPathCancelAfterRecipientsCommitIndexesMessage(t *testing.T) {
	require := require.New(t)
	f := storetest.New(t)
	if !f.Store.FTS5Available() {
		t.Skip("FTS5 not available")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "messages.xml"), `<smses count="1">
  <sms address="+15551234567" date="1717214400000" type="1" body="searchablemarker text" read="1" status="-1" contact_name="Alice" />
</smses>`)

	queryCtx := context.WithoutCancel(t.Context())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var count int
		require.NoError(f.Store.DB().QueryRowContext(queryCtx,
			`SELECT COUNT(*) FROM message_recipients WHERE recipient_type = 'to'`).Scan(&count))
		return count > 0
	})

	imp := NewImporter(f.Store, ImportOptions{OwnerPhone: "+15550000001", IncludeSMS: true})
	_, err := imp.ImportPath(ctx, dir)
	require.True(canceled(), "the cancel must land after the recipient rows commit")
	require.NoError(err)

	ids, total, err := f.Store.SearchMessageIDsQueryContext(t.Context(), &search.Query{TextTerms: []string{"searchablemarker"}}, 10)
	require.NoError(err)
	require.Equal(int64(1), total, "the saved message must be searchable")
	require.Len(ids, 1)
}

// CancelAfterCommit replaces process-wide logging, so this cannot run in parallel.
func TestSMSBatchIgnoresExcludedMMSUntilCommit(t *testing.T) {
	f := storetest.New(t)
	dir := t.TempDir()
	var records strings.Builder
	fmt.Fprintf(&records, `<smses count="%d">`, 2*smsBatchSize+1)
	for n := 0; n <= smsBatchSize; n++ {
		if n > 0 {
			records.WriteString(`<mms date="1717214400000" msg_box="1" />`)
		}
		fmt.Fprintf(&records, `<sms address="+15550100001" date="1717214400000" type="1" body="text %d" />`, n)
	}
	records.WriteString("</smses>")
	writeFile(t, filepath.Join(dir, "sms.xml"), records.String())

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var count int
		require.NoError(t, f.Store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM messages").Scan(&count))
		return count > 0
	})
	imp := NewImporter(f.Store, ImportOptions{OwnerPhone: "+15550000001", IncludeSMS: true})
	summary, err := imp.ImportPath(ctx, dir)
	require.True(t, canceled())
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, smsBatchSize, summary.RecordsProcessed)
	assert.Equal(t, smsBatchSize, summary.SMSImported)
	assert.Len(t, summary.MessageIDs, smsBatchSize)
	assertMessageCount(t, f.Store, smsBatchSize)

	summary, err = imp.ImportPath(t.Context(), dir)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.SMSImported)
	assert.Equal(t, smsBatchSize+1, summary.RecordsProcessed)
	assertMessageCount(t, f.Store, smsBatchSize+1)
}
