package cmd

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/emailtags"
)

type messageArchiveBackend interface {
	ArchiveMessage(ctx context.Context, id int64, change emailtags.ArchiveChange) (*emailtags.ArchiveResult, error)
}

func newMessageArchiveCommand(archived bool, backend messageArchiveBackend) *cobra.Command {
	var id int64
	var actionKey string
	var dryRun, asJSON, wholeChat bool
	name, short := "archive", "Archive a Gmail message or a Beeper chat"
	if !archived {
		name, short = "unarchive", "Restore a Gmail message or a Beeper chat to its inbox"
	}
	cmd := &cobra.Command{
		Use: name + " --message <id>", Short: short, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if id <= 0 {
				return errors.New("--message must be a positive archived message ID")
			}
			if err := validateActionKeyFlag(cmd, actionKey); err != nil {
				return err
			}
			client := backend
			if client == nil {
				st, _, err := OpenHTTPStore(cmd.Context())
				if err != nil {
					return err
				}
				defer func() { _ = st.Close() }()
				client = st
			}
			result, err := client.ArchiveMessage(cmd.Context(), id, emailtags.ArchiveChange{ActionKey: actionKey, Archived: &archived, DryRun: dryRun, WholeChat: wholeChat})
			if asJSON {
				if writeErr := writeMessageTagJSON(cmd, result, err, emailtags.Failure("request_failed", "Cannot set provider archive state", nil, err), "write message archive JSON"); writeErr != nil {
					return writeErr
				}
				return err
			}
			if err != nil {
				return actionReceiptError(err)
			}
			target := fmt.Sprintf("Message %d", id)
			if result.ChatID != "" {
				target = fmt.Sprintf("Beeper chat %q", result.ChatID)
			}
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: archived=%t changed=%t dry_run=%t\n", target, result.Archived, result.Changed, result.DryRun); err != nil {
				return fmt.Errorf("write message archive result: %w", err)
			}
			return writeActionReceipt(cmd, result.Receipt)
		},
	}
	cmd.Flags().StringVar(&actionKey, "action-key", "", "Reuse for the same step, change for a fresh intent")
	cmd.Flags().Int64Var(&id, "message", 0, "Archived message ID")
	cmd.Flags().BoolVar(&wholeChat, "whole-chat", false, "Archive the entire Beeper chat containing this message")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview without writing")
	cmd.Flags().BoolVar(&asJSON, flagJSON, false, "Output result as JSON")
	return cmd
}

func init() {
	rootCmd.AddCommand(newMessageArchiveCommand(true, nil), newMessageArchiveCommand(false, nil))
}
