package cmd

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/clioutput"

	"go.kenn.io/kit/packstore"
)

var repackAttachmentsCmd = &cobra.Command{
	Use:   "repack-attachments",
	Short: "Reclaim space and report unused data left in attachment packs",
	Long: `Delete unused packs and rewrite packs when more than half their files
are no longer in use. Continue past damaged content and report progress and
any unused data left in cataloged packs.

This command always runs in the msgvault daemon so it can atomically swap live
blob mappings and retire the daemon's shared pack readers before deleting old
files. It is safe to retry after interruption or a Windows file-sharing error.`,
	Args: cobra.NoArgs,
	RunE: runDaemonCLICommandHTTPFromCobra,
}

func writeRepackAttachmentsStats(out io.Writer, stats packstore.RepackStats, unused int64, packs int, failed bool) {
	_, _ = fmt.Fprintf(out,
		"Repacked %d blob(s) (%s) from %d pack(s) into %d pack(s); removed %d old pack(s).\n",
		stats.BlobsRepacked, clioutput.FormatSize(stats.BytesRepacked), stats.PacksRewritten,
		stats.PacksSealed, stats.PacksRemoved)
	if stats.MappingsPruned > 0 {
		_, _ = fmt.Fprintf(out, "Pruned %d stale packed blob mapping(s).\n", stats.MappingsPruned)
	}
	if stats.PacksDeferredOversized > 0 {
		_, _ = fmt.Fprintf(out,
			"Deferred %d oversized pack(s); they remain authoritative for a future maintenance run.\n",
			stats.PacksDeferredOversized)
	}
	if stats.BudgetExhausted {
		_, _ = fmt.Fprintln(out, "Repack byte budget reached; another run will continue with remaining sparse packs.")
	}
	if unused == 0 {
		return
	}
	reason := "Repack rewrites a pack only when more than half of its files are no longer in use"
	if stats.PacksDeferredOversized > 0 {
		reason += " and skips packs holding an oversized file"
	}
	if failed {
		reason += "; this run also could not finish"
	}
	_, _ = fmt.Fprintf(out, "%s of attachment data no longer in use remains in %d pack(s). %s.\n",
		clioutput.FormatSize(unused), packs, reason)
	if !failed && stats.PacksDeferredOversized == 0 {
		_, _ = fmt.Fprintln(out, "To erase it, on the archive host run 'msgvault daemon stop', 'msgvault attachment unpack', then 'msgvault attachment pack'. "+
			"This needs free disk space for a loose copy of every packed attachment. "+
			"Unpack stops and keeps every pack if it finds a damaged one.")
	}
}

func init() {
	rootCmd.AddCommand(repackAttachmentsCmd)
}
