package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/textutil"
)

type messageTagBackend interface {
	MessageTags(ctx context.Context, id int64, change *emailtags.MessageTagChange, mailbox string) (*emailtags.MessageTagResult, error)
}

func newMessageTagsCommand(backend messageTagBackend) *cobra.Command {
	var change emailtags.MessageTagChange
	var asJSON bool
	cmd := &cobra.Command{
		Use: "message-tags <id>", Short: "Read or update native email tags", Args: cobra.ExactArgs(1),
		Long: `Read tags from the provider or add and remove them on one archived message.
Gmail edits use existing user label IDs returned in available_tags. IMAP edits
use custom keyword atoms. Microsoft Graph edits use category names.
Use --mailbox to select a recorded IMAP mailbox copy.
Use --dry-run with an edit to preview it without writing.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id <= 0 {
				return errors.New("message ID must be a positive archived message ID")
			}
			var input *emailtags.MessageTagChange
			if len(change.Add)+len(change.Remove) > 0 {
				input = &change
			} else if change.ActionKey != "" {
				return errors.New("--action-key requires --add or --remove")
			} else if change.DryRun {
				return errors.New("--dry-run requires --add or --remove")
			}
			if err := validateActionKeyFlag(cmd, change.ActionKey); err != nil {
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
			result, err := client.MessageTags(cmd.Context(), id, input, change.Mailbox)
			if asJSON {
				if writeErr := writeMessageTagJSON(cmd, result, err, emailtags.Failure("request_failed", "Cannot read or update provider tags", result, nil), "write message tags JSON"); writeErr != nil {
					return writeErr
				}
				return err
			}
			if result != nil {
				if writeErr := writeTagText(cmd, result, input == nil, err); writeErr != nil {
					return writeErr
				}
			}
			return actionReceiptError(err)
		},
	}
	cmd.Flags().StringVar(&change.ActionKey, "action-key", "", "Reuse for the same step, change for a fresh intent")
	cmd.Flags().StringArrayVar(&change.Add, "add", nil, "Add native tag (repeatable)")
	cmd.Flags().StringArrayVar(&change.Remove, "remove", nil, "Remove native tag (repeatable)")
	cmd.Flags().StringVar(&change.Mailbox, "mailbox", "", "Exact recorded IMAP mailbox")
	cmd.Flags().BoolVar(&change.DryRun, "dry-run", false, "Preview changes without writing")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output tags or partial error as JSON")
	return cmd
}
func init() { rootCmd.AddCommand(newMessageTagsCommand(nil)) }

// writeMessageTagJSON preserves partial provider evidence and caller-specific errors.
func writeMessageTagJSON(cmd *cobra.Command, result any, err error, fallback *emailtags.MessageTagError, writeContext string) error {
	value := result
	if err != nil {
		if failure, ok := errors.AsType[*emailtags.MessageTagError](err); ok {
			value = failure
		} else {
			value = fallback
		}
	}
	data, encodeErr := json.Marshal(value)
	if encodeErr != nil {
		return encodeErr
	}
	_, writeErr := fmt.Fprintln(cmd.OutOrStdout(), string(data))
	if writeErr != nil {
		return fmt.Errorf("%s: %w", writeContext, writeErr)
	}
	return nil
}

func writeTagText(cmd *cobra.Command, result *emailtags.MessageTagResult, read bool, err error) error {
	verb := "Tags"
	if err != nil {
		verb = "Last observed tags"
	} else if result.DryRun {
		verb = "Preview tags"
	}
	if _, writeErr := fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", verb, textutil.SanitizeTerminal(strings.Join(result.Tags, ", "))); writeErr != nil {
		return fmt.Errorf("write message tags: %w", writeErr)
	}
	if read {
		for _, tag := range result.AvailableTags {
			if _, writeErr := fmt.Fprintf(cmd.OutOrStdout(), "%s\t%s\n", textutil.SanitizeTerminal(tag.ID), textutil.SanitizeTerminal(tag.Name)); writeErr != nil {
				return fmt.Errorf("write available tag: %w", writeErr)
			}
		}
	}
	if err != nil {
		return nil
	}
	return writeActionReceipt(cmd, result.Receipt)
}

func actionReceiptText(r *emailtags.Receipt) string {
	return fmt.Sprintf("action_key=%q status=%s", r.Key, textutil.SanitizeTerminal(r.Status))
}

func writeActionReceipt(cmd *cobra.Command, r *emailtags.Receipt) error {
	if r != nil {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), actionReceiptText(r)); err != nil {
			return fmt.Errorf("write action receipt: %w", err)
		}
	}
	return nil
}

func actionReceiptError(err error) error {
	if failure, ok := errors.AsType[*emailtags.MessageTagError](err); ok && failure.Receipt != nil {
		return fmt.Errorf("%w (%s)", err, actionReceiptText(failure.Receipt))
	}
	return err
}
