package cmd

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/emailtags"
)

func newMessageReadCommand(read bool) *cobra.Command {
	var message string
	var dryRun, asJSON, all bool
	name, short := "mark-read", "Mark a Beeper chat read through this message (may send a read receipt)"
	if !read {
		name, short = "mark-unread", "Mark a Beeper chat unread"
	}
	cmd := &cobra.Command{
		Use: name + " --message <id>", Short: short, Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			id, err := strconv.ParseInt(message, 10, 64)
			if err != nil || id <= 0 {
				return errors.New("--message must be a positive archived message ID")
			}
			client, _, err := OpenHTTPStore(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()
			result, err := client.MarkMessageRead(cmd.Context(), id, emailtags.ReadChange{Read: &read, DryRun: dryRun, All: all})
			if asJSON {
				if writeErr := writeMessageTagJSON(cmd, result, err, emailtags.Failure("request_failed", "Cannot set provider read state", nil, err), "write message read JSON"); writeErr != nil {
					return writeErr
				}
				return err
			}
			if err != nil {
				return err
			}
			after := "preview"
			if result.After != nil {
				after = fmt.Sprintf("read=%t unread_count=%d", result.After.Read, result.After.UnreadCount)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Beeper chat %q: before read=%t unread_count=%d, after %s, changed=%t verified=%t\n", result.ChatID, result.Before.Read, result.Before.UnreadCount, after, result.Changed, result.Verified)
			if err != nil {
				return fmt.Errorf("write Beeper read state: %w", err)
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&message, "message", "", "Archived message ID")
	if read {
		cmd.Flags().BoolVar(&all, "all", false, "Mark the entire chat read, including newer messages")
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "Preview without writing")
	cmd.Flags().BoolVar(&asJSON, flagJSON, false, "Output result as JSON")
	return cmd
}

func init() {
	rootCmd.AddCommand(newMessageReadCommand(true), newMessageReadCommand(false))
}
