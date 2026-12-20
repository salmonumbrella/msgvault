package cmd

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/beeper"
)

func newSyncBeeperContextCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "context <archive-message-id>",
		Short: "Refresh nearby messages and replies in one Beeper chat",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil || id < 1 {
				return usageErr(cmd, errors.New("expected a positive archive message ID"))
			}
			if !isDaemonCLISubprocess() {
				return runDaemonCLICommandHTTPFromCobra(cmd, args)
			}
			state := invocationFromCommand(cmd)
			if state == nil || state.cfg == nil {
				return errors.New("configuration is unavailable")
			}
			ctx, stop := withInterruptCancel(cmd, "\nInterrupted. Stopping...")
			defer stop()
			s, cleanup, err := openWritableStoreAndInitForIngestInvocation(ctx, state)
			if err != nil {
				return err
			}
			defer cleanup()
			cfg := state.cfg
			token, err := beeper.LoadToken(cfg.TokensDir())
			if err != nil {
				return err
			}
			imp := beeper.NewImporter(s, beeperClient(cfg, token))
			report, err := imp.RefreshContext(ctx, id, cfg.Beeper.AccountIncluded)
			if err != nil {
				return err
			}
			return writeBeeperContext(cmd.OutOrStdout(), report, asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, flagJSON, false, "Output the context report as JSON")
	return cmd
}

func writeBeeperContext(out io.Writer, r *beeper.ContextReport, asJSON bool) error {
	if asJSON {
		return json.MarshalWrite(out, r, json.Deterministic(true))
	}
	if _, err := fmt.Fprintf(out, "Checked %s  Anchor changed: %t\nBefore: %s\nAfter: %s\n", r.CheckedAt.Format(time.RFC3339), r.AnchorChanged, r.BeforeGap, r.AfterGap); err != nil {
		return fmt.Errorf("write Beeper context: %w", err)
	}
	for _, m := range r.Messages {
		label := m.Position
		if m.RepliesToAnchor {
			label += " [reply to anchor]"
		}
		if m.MissingParent {
			label += " [missing parent]"
		}
		if m.Deleted {
			label += " [deleted]"
		}
		if _, err := fmt.Fprintf(out, "%d  %s  %s  %s\n", m.ID, m.Timestamp.Format(time.RFC3339), label, m.Snippet); err != nil {
			return fmt.Errorf("write Beeper context: %w", err)
		}
	}
	return nil
}
