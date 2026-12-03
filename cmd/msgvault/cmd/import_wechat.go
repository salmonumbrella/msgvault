package cmd

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/wechat"
)

func newImportWechatCmd() *cobra.Command {
	var timezone string
	cmd := &cobra.Command{
		Use:   "import-wechat <identifier> <export-path>",
		Short: "Import WeChat TXT or HTML exports",
		Long:  "Import chat content exported by WechatExporter from an unencrypted iPhone or iPad backup. TXT and HTML are supported. PDF, backup databases, media, and call observations are skipped.",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !isDaemonCLISubprocess() {
				return runDaemonCLICommandHTTPFromCobraWithLocalFiles(cmd, args)
			}
			return runImportWechat(cmd, args[0], args[1], timezone)
		},
	}
	cmd.Flags().StringVar(&timezone, "timezone", "UTC", "timezone for timestamps without an explicit offset")
	return cmd
}

func runImportWechat(cmd *cobra.Command, identifier, path, timezone string) error {
	state := invocationFromCommand(cmd)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	st, cleanup, err := openWritableStoreAndInitForIngestInvocation(cmd.Context(), state)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx, stop := withInterruptCancel(cmd, "\nInterrupted. Re-run to import the remaining export.")
	defer stop()
	summary, err := wechat.Import(ctx, st, identifier, path, timezone)
	if summary == nil {
		return err
	}
	if err != nil {
		return err
	}
	if migrationErr := runPostSourceCreateMigrationsForInvocation(ctx, st, state); migrationErr != nil {
		return migrationErr
	}
	if err := rebuildCacheAfterWrite(ctx, state.cfg.DatabaseDSN(), state); err != nil {
		return err
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "Messages: %d processed, %d imported\nCall observations skipped: %d\n", summary.MessagesProcessed, summary.MessagesAdded, summary.CallsSkipped)
	return err
}

func init() { rootCmd.AddCommand(newImportWechatCmd()) }
