package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/importer"
)

func newImportSparkCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "import-spark <email>",
		Short: "Import a mailbox from Spark Desktop",
		Long: `Import plain text, recipients, and attachments from one Spark Desktop account.

In Spark, allow read access for the account under Settings -> AI Agents. Keep
Spark running, and start the daemon from the same desktop session with the
spark command on its PATH.

Run the command again to add new mail and retry failed messages. Spark does not
provide the original email or HTML.`,
		Example: `  msgvault import-spark you@example.com`,
		Args:    cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !isDaemonCLISubprocess() {
				return runDaemonCLICommandHTTPFromCobraWithLocalFiles(cmd, args)
			}
			state := invocationFromCommand(cmd)
			if state == nil || state.cfg == nil {
				return errors.New("configuration is unavailable")
			}
			ctx, stop := withInterruptCancel(cmd, "Stopping Spark import")
			defer stop()
			st, cleanup, err := openWritableStoreAndInitForIngestInvocation(ctx, state)
			if err != nil {
				return err
			}
			defer cleanup()
			summary, err := importer.ImportSpark(ctx, st, args[0], state.cfg.AttachmentsDir())
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Messages saved: %d\nMessages failed: %d\n", summary.Saved, summary.Failed)
			// Committed messages still need a cache refresh after an interruption.
			finish := context.WithoutCancel(ctx)
			if err == nil {
				err = runPostSourceCreateMigrationsForInvocation(finish, st, state)
			}
			return errors.Join(err, rebuildCacheAfterWrite(finish, state.cfg.DatabaseDSN(), state))
		},
	}
}

func init() { rootCmd.AddCommand(newImportSparkCmd()) }
