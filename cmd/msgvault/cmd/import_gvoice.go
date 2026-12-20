package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/gvoice"
	"go.kenn.io/msgvault/internal/identityops"
)

var (
	importGvoiceBefore            string
	importGvoiceAfter             string
	importGvoiceLimit             int
	noDefaultIdentityImportGVoice bool
)

var importGvoiceCmd = &cobra.Command{
	Use:   "import-gvoice <takeout-voice-dir>",
	Short: "Import Google Voice history from Takeout export",
	Long: `Import Google Voice texts, calls, and voicemails from a
Google Takeout export.

The directory should be the "Voice" folder inside the Takeout archive,
containing "Calls/" and "Phones.vcf".

Examples:
  msgvault import-gvoice /path/to/Takeout/Voice
  msgvault import-gvoice /path/to/Takeout/Voice --after 2020-01-01
  msgvault import-gvoice /path/to/Takeout/Voice --limit 100`,
	Args: cobra.ExactArgs(1),
	RunE: runImportGvoice,
}

func runImportGvoice(cmd *cobra.Command, args []string) error {
	state := invocationFromCommand(cmd)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	cfg := state.cfg
	if !isDaemonCLISubprocess() {
		return runDaemonCLICommandHTTPFromCobra(cmd, args)
	}

	takeoutDir := args[0]

	s, cleanup, err := openWritableStoreAndInitForIngestInvocation(cmd.Context(), state)
	if err != nil {
		return err
	}
	defer cleanup()

	clientOpts, err := buildGvoiceOpts(state.logger)
	if err != nil {
		return err
	}
	clientOpts = append(
		clientOpts, gvoice.WithAttachmentsDir(cfg.AttachmentsDir()),
	)

	client, err := gvoice.NewClient(takeoutDir, clientOpts...)
	if err != nil {
		return fmt.Errorf("open Google Voice takeout: %w", err)
	}
	defer func() { _ = client.Close() }()

	src, err := s.GetOrCreateSource(
		"google_voice", client.Identifier(),
	)
	if err != nil {
		return fmt.Errorf("get or create source: %w", err)
	}

	ctx, cancel := context.WithCancel(cmd.Context())
	defer cancel()

	sigChan := make(chan os.Signal, 1)
	signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigChan
		fmt.Println("\nInterrupted.")
		cancel()
	}()

	startTime := time.Now()
	fmt.Printf(
		"Importing Google Voice from %s\n", takeoutDir,
	)
	printGvoiceDateFilter()
	if importGvoiceLimit > 0 {
		fmt.Printf("Limit: %d messages\n", importGvoiceLimit)
	}
	fmt.Println()

	summary, importErr := client.Import(ctx, s, src.ID)
	interrupted := importErr != nil && importErr == ctx.Err() //nolint:errorlint // Only bare cancellation is a clean stop. A joined error must surface the other failure.
	var result error
	if importErr != nil && !interrupted {
		result = fmt.Errorf("import failed: %w", importErr)
	}

	if importErr == nil || (summary != nil && summary.MessagesImported > 0) {
		// A later failure or stop request must not skip owner setup for committed messages.
		post := context.WithoutCancel(ctx)
		phone := client.Identifier()
		// Auto-default-identity must run BEFORE the legacy migration
		// retry — see comment in account_identity.go.
		if !noDefaultIdentityImportGVoice && strings.HasPrefix(phone, "+") {
			identityops.ConfirmDefaultIdentity(post, cmd.OutOrStdout(), s, src.ID, phone, phone, "phone-e164", state.logger)
		}
		if err := runPostSourceCreateMigrationsForInvocation(post, s, state); err != nil {
			result = errors.Join(result, fmt.Errorf("post-source-create migrations: %w", err))
		}
	}

	if interrupted {
		fmt.Println("\nImport interrupted.")
	} else if result == nil {
		fmt.Println("\nGoogle Voice import complete!")
	}
	if result == nil {
		printGvoiceSummary(summary, startTime)
	}
	// Conversation and participant writes survive even a first-batch rollback.
	return errors.Join(result, rebuildCacheAfterWrite(ctx, cfg.DatabaseDSN(), state))
}

func buildGvoiceOpts(logger *slog.Logger) ([]gvoice.ClientOption, error) {
	var opts []gvoice.ClientOption
	opts = append(opts, gvoice.WithLogger(logger))

	if importGvoiceAfter != "" {
		t, err := parseChatImportDate(importGvoiceAfter)
		if err != nil {
			return nil, fmt.Errorf(
				"invalid --after date: %w",
				err,
			)
		}
		opts = append(opts, gvoice.WithAfterDate(t))
	}

	if importGvoiceBefore != "" {
		t, err := parseChatImportDate(importGvoiceBefore)
		if err != nil {
			return nil, fmt.Errorf(
				"invalid --before date: %w",
				err,
			)
		}
		opts = append(opts, gvoice.WithBeforeDate(t))
	}

	if importGvoiceLimit > 0 {
		opts = append(opts, gvoice.WithLimit(importGvoiceLimit))
	}

	return opts, nil
}

func printGvoiceDateFilter() {
	if importGvoiceAfter == "" && importGvoiceBefore == "" {
		return
	}
	parts := []string{}
	if importGvoiceAfter != "" {
		parts = append(parts, "after "+importGvoiceAfter)
	}
	if importGvoiceBefore != "" {
		parts = append(parts, "before "+importGvoiceBefore)
	}
	fmt.Printf("Date filter: %s\n", strings.Join(parts, ", "))
}

func printGvoiceSummary(
	summary *gvoice.ImportSummary,
	startTime time.Time,
) {
	if summary == nil {
		return
	}
	elapsed := time.Since(startTime)

	fmt.Printf("  Duration:         %s\n", elapsed.Round(time.Second))
	fmt.Printf(
		"  Messages:         %d imported\n",
		summary.MessagesImported,
	)
	fmt.Printf(
		"  Conversations:    %d\n",
		summary.ConversationsImported,
	)
	fmt.Printf(
		"  Participants:     %d resolved\n",
		summary.ParticipantsResolved,
	)
	if summary.Skipped > 0 {
		fmt.Printf("  Skipped:          %d\n", summary.Skipped)
	}
	if summary.MessagesImported > 0 && elapsed.Seconds() > 0 {
		rate := float64(summary.MessagesImported) / elapsed.Seconds()
		fmt.Printf("  Rate:             %.1f messages/sec\n", rate)
	}
}

func init() {
	importGvoiceCmd.Flags().StringVar(
		&importGvoiceBefore, "before", "",
		"only messages before this date (YYYY-MM-DD)",
	)
	importGvoiceCmd.Flags().StringVar(
		&importGvoiceAfter, "after", "",
		"only messages after this date (YYYY-MM-DD)",
	)
	importGvoiceCmd.Flags().IntVar(
		&importGvoiceLimit, "limit", 0,
		"limit number of messages (for testing)",
	)
	importGvoiceCmd.Flags().BoolVar(
		&noDefaultIdentityImportGVoice, "no-default-identity", false,
		noDefaultIdentityHelp,
	)
	rootCmd.AddCommand(importGvoiceCmd)
}
