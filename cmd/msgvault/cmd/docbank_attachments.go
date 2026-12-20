package cmd

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/textutil"
)

func newDocbankCmd(open func(context.Context) (*daemonclient.Client, func(), error)) *cobra.Command {
	parent := &cobra.Command{Use: "docbank", Short: "Manage the Docbank attachment mirror"}
	attachments := &cobra.Command{Use: "attachments", Short: "Mirror stored attachment bytes into Docbank"}
	var jsonOutput bool
	status := &cobra.Command{Use: "status", Short: "Show consent, delivery counts and failure reasons", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		client, cleanup, err := open(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()
		result, err := client.DocbankAttachmentStatus(cmd.Context())
		if err != nil {
			return err
		}
		if jsonOutput {
			return json.MarshalEncode(jsontext.NewEncoder(cmd.OutOrStdout()), result, json.Deterministic(true))
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "State: %s\nUpload consent: %t\nFolder: %s\n", textutil.SanitizeTerminal(string(result.State)), result.UploadConsent, textutil.SanitizeTerminal(result.Folder)); err != nil {
			return fmt.Errorf("write status: %w", err)
		}
		if result.Counts == nil {
			return nil
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Delivered: %d\nSending: %d\nFiles left to examine: %d\nFailed: %d\n", result.Counts.Delivered, result.Counts.Sending, result.Counts.Remaining, result.Counts.Failed); err != nil {
			return fmt.Errorf("write status: %w", err)
		}
		reasons := make([]string, 0, len(result.Counts.Reasons))
		for reason := range result.Counts.Reasons {
			reasons = append(reasons, reason)
		}
		sort.Strings(reasons)
		for _, reason := range reasons {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s: %d\n", textutil.SanitizeTerminal(reason), result.Counts.Reasons[reason]); err != nil {
				return fmt.Errorf("write status: %w", err)
			}
		}
		if result.LastError != nil {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Last error: %s\n", textutil.SanitizeTerminal(*result.LastError)); err != nil {
				return fmt.Errorf("write status: %w", err)
			}
		}
		if p := result.Processing; p != nil {
			if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Document profile: %s\nText extracted: %d\nProcessing: %d\nWaiting: %d\n", textutil.SanitizeTerminal(p.Profile), p.Extracted, p.Requested, p.Waiting); err != nil {
				return fmt.Errorf("write status: %w", err)
			}
			for _, reason := range slices.Sorted(maps.Keys(p.Outcomes)) {
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "Without text (%s): %d\n", textutil.SanitizeTerminal(reason), p.Outcomes[reason]); err != nil {
					return fmt.Errorf("write status: %w", err)
				}
			}
		}
		if i := result.Images; i != nil {
			out := cmd.OutOrStdout()
			if _, err := fmt.Fprintf(out, "Image profile: %s\nDelivered images: %d\nOff: %d\nHistorical: %d\nQueued: %d\nBlocked: %d\nSkipped: %d\nFailed images: %d\nPublished: %d\nText extracted: %d\nVerified empty: %d\nUnavailable: %d\nEmbeddings unconfigured: %d\nEmbeddings pending: %d\nEmbeddings unresolved: %d\nEmbeddings failed: %d\nEmbedded: %d\n", textutil.SanitizeTerminal(i.Profile), i.Delivered, i.Off, i.Historical, i.Queued, i.Blocked, i.Skipped, i.Failed, i.Published, i.Extracted, i.VerifiedEmpty, i.Unavailable, i.EmbeddingUnconfigured, i.EmbeddingPending, i.EmbeddingUnresolved, i.EmbeddingFailed, i.Embedded); err != nil {
				return fmt.Errorf("write status: %w", err)
			}
			for _, reason := range slices.Sorted(maps.Keys(i.Reasons)) {
				if _, err := fmt.Fprintf(out, "%s: %d\n", textutil.SanitizeTerminal(reason), i.Reasons[reason]); err != nil {
					return fmt.Errorf("write status: %w", err)
				}
			}
			_, err := fmt.Fprintf(out, "Retry: %s\nPixel search: %s\n", textutil.SanitizeTerminal(i.Retry), textutil.SanitizeTerminal(i.PixelSearch))
			if err != nil {
				return fmt.Errorf("write status: %w", err)
			}
		}
		return nil
	}}
	var images, apply, backfillJSON bool
	var after, previewToken string
	var limit int
	backfill := &cobra.Command{Use: "backfill", Short: "Schedule discovery of all stored attachments and retry failed uploads", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if !images && (cmd.Flags().Changed("apply") || cmd.Flags().Changed(flagJSON) || cmd.Flags().Changed("after") || cmd.Flags().Changed("limit") || cmd.Flags().Changed("preview-token")) {
			return errors.New("--apply, --preview-token, --json, --after and --limit require --images")
		}
		if apply && previewToken == "" {
			return errors.New("--apply requires --preview-token from a fresh preview")
		}
		if !apply && cmd.Flags().Changed("preview-token") {
			return errors.New("--preview-token requires --apply")
		}
		if images && (limit < 1 || limit > 100) {
			return errors.New("--limit must be between 1 and 100")
		}
		client, cleanup, err := open(cmd.Context())
		if err != nil {
			return err
		}
		defer cleanup()
		if images {
			page, err := client.BackfillDocbankImages(cmd.Context(), apply, after, limit, previewToken)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if backfillJSON {
				return json.MarshalEncode(jsontext.NewEncoder(out), page, json.Deterministic(true))
			}
			var b strings.Builder
			if page.Applied {
				b.WriteString("Applied")
			} else {
				b.WriteString("Preview")
			}
			fmt.Fprintf(&b, " (%d images)\nText bindings: %v\nQuery bindings: %v\n", len(page.Files), page.Profile.EmbeddingBindings, page.Profile.QueryEmbeddingBindings)
			for _, file := range page.Files {
				p := file.Plan
				fmt.Fprintf(&b, "%s %s (node %d, version %s, profile %s) %s\n", file.ContentHash, file.Name, file.Selector.NodeID, file.Selector.ContentVersionID, file.Selector.Profile, file.Reason)
				if file.Outcome != "" {
					fmt.Fprintf(&b, "  Saved: %s  Text: %s  Embeddings: %s\n", file.Outcome, file.TextState, file.EmbeddingState)
				}
				fmt.Fprintf(&b, "  Grant: %s  Disclosed: %v  Retained: %v\n", p.ConsentState, p.DisclosedClasses, p.RetainedClasses)
				for _, hop := range p.Flow {
					rt := hop.RuntimeDisclosure
					fmt.Fprintf(&b, "  %s via %s (%s), input %v, processors %s / %s, model %s %s, endpoint %s\n", hop.Capability, hop.ProviderID, hop.TrustBoundary, hop.InputClasses, rt.ImmediateProcessor, rt.UltimateProcessor, rt.Model, rt.ModelRevision, rt.Endpoint)
				}
			}
			if page.After != "" {
				if !page.Applied {
					fmt.Fprintf(&b, "Apply: msgvault docbank attachments backfill --images --limit %d", limit)
					if after != "" {
						fmt.Fprintf(&b, " --after %s", after)
					}
					fmt.Fprintf(&b, " --apply --preview-token %s\n", page.PreviewToken)
				}
				fmt.Fprintf(&b, "Next page: --after %s\n", page.After)
			}
			_, err = fmt.Fprint(out, textutil.SanitizeTerminalMultiline(b.String()))
			if err != nil {
				return fmt.Errorf("write image backfill: %w", err)
			}
			return nil
		}
		if err := client.BackfillDocbankAttachments(cmd.Context()); err != nil {
			return err
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "Attachment mirror backfill scheduled. Use msgvault docbank attachments status to follow progress."); err != nil {
			return fmt.Errorf("write attachment mirror backfill status: %w", err)
		}
		return nil
	}}
	backfill.Flags().BoolVar(&images, "images", false, "Preview delivered images for text extraction")
	backfill.Flags().BoolVar(&apply, "apply", false, "Enroll this image page and retry settled failures")
	backfill.Flags().StringVar(&previewToken, "preview-token", "", "Token from the image preview being applied")
	backfill.Flags().StringVar(&after, "after", "", "Start after this image content hash")
	backfill.Flags().IntVar(&limit, "limit", 20, "Images per page (1 to 100)")
	backfill.Flags().BoolVar(&backfillJSON, flagJSON, false, "Output the image page as JSON")
	status.Flags().BoolVar(&jsonOutput, flagJSON, false, "Output structured JSON")
	attachments.AddCommand(status, backfill)
	parent.AddCommand(attachments)
	return parent
}

func init() {
	rootCmd.AddCommand(newDocbankCmd(func(ctx context.Context) (*daemonclient.Client, func(), error) {
		client, _, err := OpenHTTPStore(ctx)
		return client, func() {
			if client != nil {
				_ = client.Close()
			}
		}, err
	}))
}
