package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/textutil"
)

type providerActionBackend interface {
	ListProviderActions(ctx context.Context, q emailtags.ActionQuery) (*emailtags.ActionList, error)
}

func validateActionKeyFlag(cmd *cobra.Command, key string) error {
	if !cmd.Flags().Changed("action-key") {
		return nil
	}
	return emailtags.ValidateActionKey(key)
}

func newProviderActionsCommand(backend providerActionBackend) *cobra.Command {
	var q emailtags.ActionQuery
	var asJSON bool
	cmd := &cobra.Command{Use: "provider-actions", Short: "List local tag and archive receipts", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := validateActionKeyFlag(cmd, q.Key); err != nil {
			return err
		}
		if cmd.Flags().Changed("message") && q.MessageID <= 0 {
			return errors.New("--message must be a positive archived message ID")
		}
		if q.Limit < 1 || q.Limit > 100 {
			return errors.New("--limit must be between 1 and 100")
		}
		if q.MessageID == 0 && !q.Failed && q.Key == "" {
			return errors.New("provide --message, --action-key or --failed")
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
		list, err := client.ListProviderActions(cmd.Context(), q)
		if err != nil {
			return err
		}
		if asJSON {
			data, err := json.Marshal(list)
			if err != nil {
				return err
			}
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(data)); err != nil {
				return fmt.Errorf("write provider actions JSON: %w", err)
			}
			return nil
		}
		for _, r := range list.Actions {
			line := fmt.Sprintf("%d\t%s\t%+q\t%s\t%s\tattempts=%d\t%s", r.MessageID, r.Actor, r.Key, r.Kind, r.Status, r.Attempts, r.LastError)
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), textutil.SanitizeTerminal(line)); err != nil {
				return fmt.Errorf("write provider action: %w", err)
			}
		}
		return nil
	}}
	cmd.Flags().Int64Var(&q.MessageID, "message", 0, "Archived message or a message in the Beeper chat")
	cmd.Flags().StringVar(&q.Key, "action-key", "", "Exact step key")
	cmd.Flags().BoolVar(&q.Failed, "failed", false, "Only failed steps")
	cmd.Flags().IntVar(&q.Limit, "limit", 50, "Page size (1–100)")
	cmd.Flags().IntVar(&q.Offset, "offset", 0, "Rows to skip")
	cmd.Flags().BoolVar(&asJSON, "json", false, "Output receipts as JSON")
	return cmd
}
func init() { rootCmd.AddCommand(newProviderActionsCommand(nil)) }
