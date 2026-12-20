package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

// Ctrl-C can land while the import commits its last writes. The import
// itself succeeded, so recording the owner's default identity and the
// post-import migrations must still finish instead of failing the command.
// Not parallel: it replaces the process-wide slog default and SQL log options.
func TestImportGvoiceCancelAtFinalCommitFinishesPostImportSteps(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	testCfg := lifecycleTestConfig(t.TempDir())
	testCtx := withStoreResolverConfig(t, testCfg)
	markDaemonCLISubprocessForTest(t)
	voice := writeGvoiceCLIExport(t)

	queryCtx := context.WithoutCancel(t.Context())
	probe, err := store.Open(testCfg.DatabaseDSN())
	require.NoError(err)
	t.Cleanup(func() { assert.NoError(probe.Close()) })
	ctx, cancel := context.WithCancel(testCtx)
	defer cancel()
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var counted int
		require.NoError(probe.DB().QueryRowContext(queryCtx,
			`SELECT COALESCE(SUM(message_count), 0) FROM conversations`).Scan(&counted))
		return counted > 0
	})

	cmd := &cobra.Command{Use: "import-gvoice"}
	cmd.SetContext(ctx)
	runErr := runImportGvoice(cmd, []string{voice})
	require.True(canceled(), "the cancel must land after the import commits")
	require.NoError(runErr)

	var sourceID int64
	require.NoError(probe.DB().QueryRowContext(t.Context(),
		`SELECT id FROM sources WHERE source_type = 'google_voice'`).Scan(&sourceID))
	identities, err := probe.ListAccountIdentitiesContext(t.Context(), sourceID)
	require.NoError(err)
	require.Len(identities, 1)
	assert.Equal("+15550000000", identities[0].Address)
}

func writeGvoiceCLITexts(t *testing.T) string {
	t.Helper()
	voice := writeGvoiceCLIExportBase(t)
	var html strings.Builder
	html.WriteString(`<html><body><div class="hChatLog hfeed">`)
	// Leave one more text to process after the first commit.
	for i := range 51 {
		fmt.Fprintf(&html, `<div class="message"><abbr class="dt" title="2024-01-02T03:00:%02d.000Z">Jan 2</abbr>
<cite class="sender vcard"><a class="tel" href="tel:+12025550101"><span class="fn">Peer</span></a></cite>
<q>text%d</q></div>`, i, i)
	}
	html.WriteString("</div></body></html>")
	path := filepath.Join(voice, "Calls", "Peer - Text - 2024-01-02T03_00_00Z.html")
	require.NoError(t, os.WriteFile(path, []byte(html.String()), 0o600))
	return voice
}

func TestImportGvoiceCancelPreservesStatsFailure(t *testing.T) {
	cfg := lifecycleTestConfig(t.TempDir())
	ctx, cancel := context.WithCancel(withStoreResolverConfig(t, cfg))
	defer cancel()
	markDaemonCLISubprocessForTest(t)
	probe := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
	_, err := probe.DB().ExecContext(t.Context(), `CREATE TRIGGER reject_stats BEFORE UPDATE OF message_count ON conversations
		WHEN NEW.message_count > 0 BEGIN SELECT RAISE(ABORT, 'reject voice stats'); END`)
	require.NoError(t, err)
	canceled := testutil.CancelAfterCommit(t, cancel, func() bool {
		var count int
		require.NoError(t, probe.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM messages").Scan(&count))
		return count == 50
	})

	cmd := &cobra.Command{Use: "import-gvoice"}
	cmd.SetContext(ctx)
	err = runImportGvoice(cmd, []string{writeGvoiceCLITexts(t)})
	require.True(t, canceled())
	require.ErrorContains(t, err, "reject voice stats")
	require.ErrorIs(t, err, context.Canceled)
}

func TestImportGvoiceRollbackFinalizesCommittedWork(t *testing.T) {
	for _, tc := range []struct {
		name      string
		committed int
	}{
		{"first batch", 0},
		{"second batch", 50},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := lifecycleTestConfig(t.TempDir())
			ctx := withStoreResolverConfig(t, cfg)
			markDaemonCLISubprocessForTest(t)
			probe := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
			_, err := probe.DB().ExecContext(ctx, fmt.Sprintf(`CREATE TRIGGER reject_batch BEFORE INSERT ON messages
				WHEN NEW.snippet = 'text%d' BEGIN SELECT RAISE(ROLLBACK, 'reject voice batch'); END`, tc.committed))
			require.NoError(t, err)
			cacheErr := errors.New("voice cache export failed")
			buildCacheBeforeMessagesExportHook = func() error { return cacheErr }
			t.Cleanup(func() { buildCacheBeforeMessagesExportHook = nil })

			cmd := &cobra.Command{Use: "import-gvoice"}
			cmd.SetContext(ctx)
			err = runImportGvoice(cmd, []string{writeGvoiceCLITexts(t)})
			require.ErrorContains(t, err, "reject voice batch")
			require.ErrorIs(t, err, cacheErr)

			// Conversation preparation survives even a first-batch rollback.
			var sourceID int64
			var count int
			require.NoError(t, probe.DB().QueryRowContext(ctx,
				"SELECT source_id, (SELECT COUNT(*) FROM messages) FROM conversations").Scan(&sourceID, &count))
			require.Equal(t, tc.committed, count)
			if count > 0 {
				identities, err := probe.ListAccountIdentitiesContext(ctx, sourceID)
				require.NoError(t, err)
				require.Len(t, identities, 1)
				assert.Equal(t, "+15550000000", identities[0].Address)
			}
		})
	}
}
