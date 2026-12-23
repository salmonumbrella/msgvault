package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/discord"
)

func newImportDiscordCallsCmd() *cobra.Command {
	var me string
	var noDefaultIdentity bool
	command := &cobra.Command{
		Use:   "discord-calls --me <discord-user-id> <file>",
		Short: "Import calls from DiscordChatExporter JSON or native Discord messages",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !isDaemonCLISubprocess() {
				return runDaemonCLICommandHTTPFromCobraWithLocalFiles(cmd, args)
			}
			state := invocationFromCommand(cmd)
			if state == nil || state.cfg == nil {
				return errors.New("configuration is unavailable")
			}
			st, cleanup, err := openWritableStoreAndInitForIngestInvocation(cmd.Context(), state)
			if err != nil {
				return err
			}
			defer cleanup()
			ctx, stop := withInterruptCancel(cmd, "\nInterrupted. Re-run the import to continue.")
			defer stop()
			summary, err := discord.ImportCalls(ctx, st, me, args[0])
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out, "Discord calls: %d added, %d updated, %d kept native\n", summary.MessagesAdded, summary.MessagesUpdated, summary.KeptNative)
			if summary.MessagesAdded+summary.MessagesUpdated > 0 {
				// Refresh committed calls even after cancellation.
				cleanupCtx := context.WithoutCancel(ctx)
				err = errors.Join(err, runExportPostImportMigrations(cleanupCtx, out, st, summary.SourceID, noDefaultIdentity, state), rebuildCacheAfterWrite(cleanupCtx, state.cfg.DatabaseDSN(), state))
			}
			return err
		},
	}
	command.Flags().StringVar(&me, "me", "", "your Discord user ID (required)")
	_ = command.MarkFlagRequired("me")
	command.Flags().BoolVar(&noDefaultIdentity, "no-default-identity", false, noDefaultIdentityHelp)
	return command
}

func init() { importCmd.AddCommand(newImportDiscordCallsCmd()) }
