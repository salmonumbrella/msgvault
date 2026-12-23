package cmd

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/zoomphone"
)

var newZoomPhoneClient = zoomphone.NewClient

func newImportZoomPhoneCmd() *cobra.Command {
	var account string
	command := &cobra.Command{
		Use:   "zoom-phone --account-email <email>",
		Short: "Import the last six months of your Zoom Phone calls",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			owner, err := apiimport.NormalizeEmail("--account-email", account)
			if err != nil {
				return err
			}
			if !isDaemonCLISubprocess() {
				return runDaemonCLICommandHTTPFromCobra(cmd, args)
			}
			return runImportZoomPhone(cmd, owner)
		},
	}
	command.Flags().StringVar(&account, "account-email", "", "Zoom Phone account email (required)")
	return command
}

func runImportZoomPhone(cmd *cobra.Command, owner string) error {
	state := invocationFromCommand(cmd)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	ctx, stop := withInterruptCancel(cmd, "\nInterrupted. Re-run to continue.")
	defer stop()
	client, err := newZoomPhoneClient(ctx, zoomphone.DefaultBaseURL, state.cfg.ZoomPhone.TokenCommand)
	if err != nil {
		return err
	}
	st, cleanup, err := openWritableStoreAndInitForIngestInvocation(ctx, state)
	if err != nil {
		return err
	}
	defer cleanup()
	summary, err := client.Import(ctx, st, owner, time.Now())
	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Zoom Phone calls: %d new, %d already archived, %d skipped\n", summary.New, summary.Existing, summary.Skipped)
	if summary.SourceID != 0 {
		// Refresh identities and cache for calls committed before a failure or cancellation.
		cleanupCtx := context.WithoutCancel(ctx)
		err = errors.Join(err, runExportPostImportMigrations(cleanupCtx, out, st, summary.SourceID, false, state), rebuildCacheAfterWrite(cleanupCtx, state.cfg.DatabaseDSN(), state))
	}
	return err
}

func init() { importCmd.AddCommand(newImportZoomPhoneCmd()) }
