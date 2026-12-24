package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/attachmentpolicy"
	"go.kenn.io/msgvault/internal/cachebuild"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/imessage"
	"go.kenn.io/msgvault/internal/importer"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

var (
	cleanTapbacks, applyTapbacks bool
	undoTapbacks                 string
	tapbackSourceID              int64

	importImessageDBPath        string
	importImessageBefore        string
	importImessageAfter         string
	importImessageLimit         int
	importImessageMe            string
	importImessageContacts      string
	importImessageMessagesRoot  string
	importImessageNoAttachments bool
	importImessageNoBuildCache  bool

	importImessageMaxMediaMB int64
)

var importImessageCmd = &cobra.Command{
	Use:   "import-imessage",
	Short: "Import iMessages from local database",
	Long: `Import iMessages from macOS's local Messages database (chat.db).

Reads messages from ~/Library/Messages/chat.db and stores them in the
msgvault archive. This is a read-only operation that does not modify
the iMessage database.

Available local attachments are copied with their messages. Missing or
offloaded files remain unavailable; this command does not fetch iCloud media.
Use --messages-root to select a copied Messages folder; only its
Attachments and StickerCache folders are read.

Requires Full Disk Access permission in System Settings > Privacy & Security.

Date filters:
  --after 2024-01-01     Only messages on or after this date
  --before 2024-12-31    Only messages before this date

Contact names:
  chat.db only stores phone/email handles, not contact names. Pass
  --contacts /path/to/contacts.vcf to backfill display names from a
  vCard export (e.g. macOS Contacts.app → File → Export → Export vCard).

Examples:
  msgvault import-imessage
  msgvault import-imessage --after 2024-01-01
  msgvault import-imessage --limit 100
  msgvault import-imessage --db-path /path/to/chat.db
  msgvault import-imessage --contacts ~/contacts.vcf`,
	Args:    cobra.NoArgs,
	PreRunE: validateImessageFlags,
	RunE:    runImportImessage,
}

// Validate cleanup and import options before opening the store.
func validateImessageFlags(cmd *cobra.Command, _ []string) error {
	if cmd.Flags().Changed("source-id") {
		if !cleanTapbacks || cmd.Flags().Changed("undo") {
			return usageErr(cmd, errors.New("--source-id requires --clean-tapbacks preview or apply"))
		}
		if tapbackSourceID <= 0 {
			return usageErr(cmd, errors.New("--source-id must be positive"))
		}
	}
	if !cleanTapbacks && (applyTapbacks || cmd.Flags().Changed("undo")) {
		return usageErr(cmd, errors.New("--apply and --undo require --clean-tapbacks"))
	}
	if cmd.Flags().Changed("undo") && (applyTapbacks || undoTapbacks == "") {
		return usageErr(cmd, errors.New("--undo requires a batch and cannot be combined with --apply"))
	}
	if cleanTapbacks {
		for _, name := range []string{"after", "before", "limit", "contacts", "messages-root", "no-attachments", "max-media-mb"} {
			if cmd.Flags().Changed(name) {
				return usageErr(cmd, fmt.Errorf("--%s cannot be combined with --clean-tapbacks", name))
			}
		}
	}
	if importImessageMaxMediaMB < 0 {
		return usageErr(cmd, errors.New("--max-media-mb must be non-negative"))
	}
	if importImessageMaxMediaMB > math.MaxInt64>>20 {
		return usageErr(cmd, errors.New("--max-media-mb is too large"))
	}
	return nil
}

// imessageMediaPolicy is the media policy for Messages, shared by import and
// purge. It applies the [imessage] config limits and lets a positive
// --max-media-mb override the size cap (import passes 0 for no override).
func imessageMediaPolicy(overrideMB int64, cfg *config.Config) attachmentpolicy.Policy {
	policy := cfg.IMessage.MediaPolicy()
	if overrideMB > 0 {
		policy.MaxBytes = overrideMB << 20
	}
	return policy
}

func runImportImessage(cmd *cobra.Command, args []string) error {
	state := invocationFromCommand(cmd)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	if !isDaemonCLISubprocess() {
		return runDaemonCLICommandHTTPFromCobraWithLocalFiles(cmd, args)
	}

	if cleanTapbacks {
		return runTapbackCleanup(cmd.Context(), state)
	}

	s, cleanup, err := openWritableStoreAndInitForIngestInvocation(cmd.Context(), state)
	if err != nil {
		return err
	}
	defer cleanup()

	chatDBPath, err := resolveChatDBPath(state.cfg.IMessage.DBPath)
	if err != nil {
		return err
	}

	clientOpts, err := buildImessageOpts(
		state.logger, state.cfg.AttachmentsDir(), importImessageMessagesRoot,
		importImessageNoAttachments,
		imessageMediaPolicy(importImessageMaxMediaMB, state.cfg),
	)
	if err != nil {
		return err
	}
	me := importImessageMe
	if me == "" {
		me = state.cfg.IMessage.Me
	}
	if me != "" {
		clientOpts = append(
			clientOpts, imessage.WithOwnerHandle(me),
		)
	}

	client, err := imessage.NewClient(cmd.Context(), chatDBPath, clientOpts...)
	if err != nil {
		return fmt.Errorf("open iMessage database: %w", err)
	}
	defer func() { _ = client.Close() }()

	src, err := resolveImessageSource(s)
	if err != nil {
		return fmt.Errorf("get or create source: %w", err)
	}
	if err := runPostSourceCreateMigrationsForInvocation(cmd.Context(), s, state); err != nil {
		return fmt.Errorf("post-source-create migrations: %w", err)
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
	totalEstimate := client.CountFilteredMessages(ctx)
	fmt.Printf("Importing iMessages from %s\n", chatDBPath)
	if totalEstimate > 0 {
		fmt.Printf("Messages to import: ~%d\n", totalEstimate)
	}
	printImessageDateFilter()
	if importImessageLimit > 0 {
		fmt.Printf("Limit: %d messages\n", importImessageLimit)
	}
	fmt.Println()

	summary, err := importImessageRecorded(ctx, s, client, src.ID)
	if err != nil {
		if ctx.Err() != nil {
			fmt.Println("\nImport interrupted.")
			printImessageSummary(summary, startTime)
			return finishImessageImport(ctx, s, state, summary)
		}
		if errors.Is(err, imessage.ErrAttachmentImport) {
			printImessageSummary(summary, startTime)
			finishErr := finishImessageImport(ctx, s, state, summary)
			importErr := fmt.Errorf("import failed: %w", err)
			if finishErr != nil {
				return errors.Join(importErr, fmt.Errorf("finish iMessage import: %w", finishErr))
			}
			return importErr
		}
		return fmt.Errorf("import failed: %w", err)
	}

	printImessageSummary(summary, startTime)
	return finishImessageImport(ctx, s, state, summary)
}

// finishImessageImport runs the post-import name backfill, refreshes
// generated chat titles, and rebuilds the analytics cache when those changes
// affect existing rows inside the published message boundary.
func finishImessageImport(ctx context.Context, s *store.Store, state *invocation, summary *imessage.ImportSummary) error {
	// An interrupted import still committed rows; finish the name backfill,
	// retitling, and cache refresh for them instead of failing on the
	// cancelled context.
	ctx = context.WithoutCancel(ctx)
	if state == nil || state.cfg == nil {
		return errors.New("configuration is unavailable")
	}
	mutated := false

	if importImessageContacts != "" {
		if applyImessageContacts(ctx, s, importImessageContacts) {
			mutated = true
		}
	}

	if retitleImessageChats(ctx, s) {
		mutated = true
	}

	if importImessageNoBuildCache {
		return nil
	}

	return refreshImessageCache(ctx, state, mutated || (summary != nil && summary.DatesCleared > 0))
}

func refreshImessageCache(ctx context.Context, state *invocation, force bool) error {
	cfg := state.cfg
	dbPath := cfg.DatabaseDSN()
	if !store.IsPostgresURL(dbPath) && force {
		// Title/display_name updates aren't visible to the message-id-keyed
		// staleness check, so the standard rebuildCacheAfterWrite would skip.
		// A date clear also leaves the message ID unchanged, so it must re-export
		// messages.parquet as well as the affected conversation datasets, while
		// still keeping committed email message_records.
		if _, err := cachebuild.BuildFullKeepingMailRecords(
			ctx,
			dbPath,
			cfg.AnalyticsDir(),
			"iMessage post-import updates",
			cachebuild.AnalyticsBuilderOverrides(cfg.Analytics),
		); err != nil {
			return fmt.Errorf("refresh analytics cache: %w", err)
		}
		return nil
	}

	return rebuildCacheAfterWrite(ctx, dbPath, state)
}

func retitleImessageChats(ctx context.Context, s *store.Store) bool {
	n, err := s.RetitleImessageChats(ctx)
	if err != nil {
		fmt.Printf("\nWarning: could not refresh iMessage chat titles: %v\n", err)
		return false
	}
	if n > 0 {
		fmt.Printf("iMessage chat titles refreshed: %d\n", n)
		return true
	}
	return false
}

// applyImessageContacts loads a vCard file and backfills display_name
// for participants matched by phone or email. Only updates participants
// that already exist (created during message import) and whose name is
// currently empty — first-writer-wins from earlier sources is preserved.
// Returns true if any participant was updated.
func applyImessageContacts(ctx context.Context, s *store.Store, vcfPath string) bool {
	contacts, err := vcard.ParseFile(vcfPath)
	if err != nil {
		fmt.Printf("\nWarning: could not read contacts %s: %v\n", vcfPath, err)
		return false
	}

	var phoneMatches, emailMatches int
	var phoneErrors, emailErrors int
	var firstPhoneErr, firstEmailErr error
	for _, c := range contacts {
		if c.FullName == "" {
			continue
		}
		for _, phone := range c.Phones {
			// Use the iMessage-scoped variant so legacy participants
			// whose display_name was poisoned with the raw phone string
			// (older import-imessage runs) get cleared and replaced.
			updated, err := s.UpdateImessageParticipantDisplayNameByPhone(ctx, phone, c.FullName)
			if err != nil {
				if firstPhoneErr == nil {
					firstPhoneErr = err
				}
				phoneErrors++
				continue
			}
			if updated {
				phoneMatches++
			}
		}
		for _, email := range c.Emails {
			updated, err := s.UpdateParticipantDisplayNameByEmail(ctx, email, c.FullName)
			if err != nil {
				if firstEmailErr == nil {
					firstEmailErr = err
				}
				emailErrors++
				continue
			}
			if updated {
				emailMatches++
			}
		}
	}

	fmt.Println()
	fmt.Println("Contacts applied:")
	fmt.Printf("  Source:           %s (%d entries)\n", vcfPath, len(contacts))
	fmt.Printf("  Names backfilled: %d by phone, %d by email\n",
		phoneMatches, emailMatches)
	if phoneErrors > 0 || emailErrors > 0 {
		fmt.Fprintf(os.Stderr,
			"Warning: %d phone update(s) and %d email update(s) failed.\n",
			phoneErrors, emailErrors)
		if firstPhoneErr != nil {
			fmt.Fprintf(os.Stderr, "  First phone error: %v\n", firstPhoneErr)
		}
		if firstEmailErr != nil {
			fmt.Fprintf(os.Stderr, "  First email error: %v\n", firstEmailErr)
		}
	}
	return phoneMatches > 0 || emailMatches > 0
}

func resolveChatDBPath(configPath string) (string, error) {
	path := importImessageDBPath
	if path == "" {
		path = configPath
	}
	if path != "" {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return "", fmt.Errorf(
				"iMessage database not found at %s",
				path,
			)
		}
		return path, nil
	}

	path, err := defaultChatDBPath()
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return "", fmt.Errorf(
			"iMessage database not found at %s\n\n"+
				"Make sure you're running on macOS with Messages enabled",
			path,
		)
	}
	return path, nil
}

func defaultChatDBPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("get home directory: %w", err)
	}
	return filepath.Join(home, "Library", "Messages", "chat.db"), nil
}

// importImessageRecorded preserves partial progress even when an import fails.
func importImessageRecorded(ctx context.Context, s *store.Store, client *imessage.Client, sourceID int64) (summary *imessage.ImportSummary, retErr error) {
	syncID, err := s.StartSync(sourceID, "imessage_import")
	if err != nil {
		return nil, fmt.Errorf("start sync: %w", err)
	}
	scoped := s.ScopedToSync(sourceID, syncID)
	record := func(sum imessage.ImportSummary) error {
		return scoped.UpdateSyncCheckpoint(syncID, imessageCheckpoint(sum))
	}
	defer func() {
		if summary != nil {
			recordUnreadable(ctx, scoped, syncID, summary.Unreadable)
			if err := record(*summary); err != nil {
				retErr = errors.Join(retErr, fmt.Errorf("record sync progress: %w", err))
			}
		}
		if retErr != nil && !importer.OnlyErrorsOf(retErr, imessage.ErrAttachmentImport) {
			if summary != nil {
				retErr = errors.Join(retErr, scoped.FailSyncWithCheckpoint(syncID, retErr.Error(), imessageCheckpoint(*summary)))
			} else {
				retErr = errors.Join(retErr, scoped.FailSync(syncID, retErr.Error()))
			}
			return
		}
		if err := scoped.CompleteSyncAndPreserveSourceCursorContext(context.WithoutCancel(ctx), syncID, sourceID, ""); err != nil {
			retErr = errors.Join(retErr, fmt.Errorf("complete sync: %w", err))
		}
	}()
	return client.ImportWithProgress(ctx, scoped, sourceID, func(sum imessage.ImportSummary) {
		_ = record(sum)
	})
}

func recordUnreadable(ctx context.Context, s *store.Store, syncID int64, items []imessage.UnreadableMessage) {
	// Preserve run details even when the import was canceled.
	ctx = context.WithoutCancel(ctx)
	for _, item := range items {
		message := "Couldn't read the text of a message"
		if item.ChatName != "" {
			message += " in " + item.ChatName
		}
		if !item.Date.IsZero() {
			message += " on " + item.Date.Local().Format("2006-01-02")
		}
		if err := s.RecordSyncRunItemContext(ctx, store.SyncRunItem{
			SyncRunID: syncID, SourceMessageID: strconv.FormatInt(item.RowID, 10),
			Phase: "ingest", Status: store.SyncRunItemStatusError,
			ErrorKind: "imessage_text_unreadable", ErrorMessage: message,
		}); err != nil {
			slog.WarnContext(ctx, "failed to record unreadable message", "error", err)
		}
	}
}

func imessageCheckpoint(sum imessage.ImportSummary) *store.Checkpoint {
	return &store.Checkpoint{
		MessagesProcessed: int64(sum.MessagesImported + sum.Skipped),
		MessagesAdded:     int64(sum.MessagesAdded),
		MessagesUpdated:   int64(sum.MessagesUpdated),
		ErrorsCount:       int64(sum.Errors()),
	}
}

func buildImessageOpts(logger *slog.Logger, attachmentsDir, messagesRoot string, noAttachments bool, policy attachmentpolicy.Policy) ([]imessage.ClientOption, error) {
	if noAttachments {
		attachmentsDir, messagesRoot = "", ""
	}
	opts := []imessage.ClientOption{
		imessage.WithImessageLogger(logger),
		imessage.WithAttachments(attachmentsDir, messagesRoot, policy),
	}

	if importImessageAfter != "" {
		t, err := parseChatImportDate(importImessageAfter)
		if err != nil {
			return nil, fmt.Errorf(
				"invalid --after date: %w", err,
			)
		}
		opts = append(opts, imessage.WithAfterDate(t))
	}

	if importImessageBefore != "" {
		t, err := parseChatImportDate(importImessageBefore)
		if err != nil {
			return nil, fmt.Errorf(
				"invalid --before date: %w", err,
			)
		}
		opts = append(opts, imessage.WithBeforeDate(t))
	}

	if importImessageLimit > 0 {
		opts = append(opts, imessage.WithLimit(importImessageLimit))
	}

	return opts, nil
}

func printImessageDateFilter() {
	if importImessageAfter == "" && importImessageBefore == "" {
		return
	}
	parts := []string{}
	if importImessageAfter != "" {
		parts = append(parts, "after "+importImessageAfter)
	}
	if importImessageBefore != "" {
		parts = append(parts, "before "+importImessageBefore)
	}
	fmt.Printf("Date filter: %s\n", strings.Join(parts, ", "))
}

func printImessageSummary(
	summary *imessage.ImportSummary,
	startTime time.Time,
) {
	if summary == nil {
		return
	}
	elapsed := time.Since(startTime)
	fmt.Println()
	fmt.Println("iMessage import complete!")
	fmt.Printf("  Duration:         %s\n", elapsed.Round(time.Second))
	fmt.Printf("  Messages:         %d imported, %d added, %d updated\n", summary.MessagesImported, summary.MessagesAdded, summary.MessagesUpdated)
	fmt.Printf("  Conversations:    %d\n", summary.ConversationsImported)
	fmt.Printf("  Participants:     %d resolved\n", summary.ParticipantsResolved)
	if summary.TapbacksDropped > 0 {
		fmt.Printf("  Tapbacks dropped: %d\n", summary.TapbacksDropped)
	}
	if summary.Skipped > 0 {
		fmt.Printf("  Skipped:          %d\n", summary.Skipped)
	}
	if summary.AttachmentFailures > 0 {
		fmt.Printf("  Attachment errors: %d messages\n", summary.AttachmentFailures)
	}
	if summary.AttachmentsUnavailable > 0 {
		fmt.Printf("  Attachments unavailable: %d (%s)\n", summary.AttachmentsUnavailable, unavailableAttachmentHint())
	}
	if summary.AttachmentsSkipped > 0 {
		fmt.Printf("  Attachments skipped: %d (media policy or path outside the Messages folder%s)\n", summary.AttachmentsSkipped, messagesRootHint())
	}
	if summary.BodiesUndecoded > 0 {
		fmt.Printf("  Unreadable text:  %d %s\n", summary.BodiesUndecoded, plural(int64(summary.BodiesUndecoded), "error", "errors"))
	}
	if summary.DatesCleared > 0 {
		fmt.Printf("  Dates cleared:    %d\n", summary.DatesCleared)
	}
	if summary.MessagesImported > 0 && elapsed.Seconds() > 0 {
		rate := float64(summary.MessagesImported) / elapsed.Seconds()
		fmt.Printf("  Rate:             %.1f messages/sec\n", rate)
	}
}

// unavailableAttachmentHint names the usual causes of unreadable attachment files.
func unavailableAttachmentHint() string {
	return "file missing or unreadable; check Full Disk Access" + messagesRootHint()
}

// messagesRootHint points at --messages-root when a custom database is read without one.
func messagesRootHint() string {
	if importImessageDBPath != "" && importImessageMessagesRoot == "" {
		return ", or pass --messages-root for a copied Messages folder"
	}
	return ""
}

// resolveImessageSource finds or creates the apple_messages source.
// Among non-"local" sources, prefers the one with the highest ID
// (most recently created), which is more likely in active use.
func resolveImessageSource(s *store.Store) (*store.Source, error) {
	sources, err := s.ListSources(sourceTypeAppleMessages)
	if err != nil {
		return nil, err
	}
	if src := store.SelectImessageSource(sources); src != nil {
		return src, nil
	}
	return s.GetOrCreateSource(sourceTypeAppleMessages, localValue)
}

func init() {
	importImessageCmd.Flags().Int64Var(&tapbackSourceID, "source-id", 0, "active Apple Messages source ID for --clean-tapbacks preview or apply")
	importImessageCmd.Flags().BoolVar(&cleanTapbacks, "clean-tapbacks", false, "preview cleanup of archived standalone reactions")
	importImessageCmd.Flags().BoolVar(&applyTapbacks, "apply", false, "record reactions and hide represented messages with --clean-tapbacks")
	importImessageCmd.Flags().StringVar(&undoTapbacks, "undo", "", "restore messages hidden by a --clean-tapbacks batch")
	importImessageCmd.Flags().StringVar(
		&importImessageDBPath, "db-path", "",
		"path to chat.db (default: ~/Library/Messages/chat.db)",
	)
	importImessageCmd.Flags().StringVar(
		&importImessageBefore, "before", "",
		"only messages before this date (YYYY-MM-DD)",
	)
	importImessageCmd.Flags().StringVar(
		&importImessageAfter, "after", "",
		"only messages after this date (YYYY-MM-DD)",
	)
	importImessageCmd.Flags().IntVar(
		&importImessageLimit, "limit", 0,
		"limit number of messages (for testing)",
	)
	importImessageCmd.Flags().StringVar(
		&importImessageMe, "me", "",
		"your phone/email for recipient tracking (default: source identifier 'local')",
	)
	importImessageCmd.Flags().StringVar(
		&importImessageContacts, "contacts", "",
		"path to .vcf file used to backfill participant display names by phone/email",
	)
	importImessageCmd.Flags().StringVar(
		&importImessageMessagesRoot, "messages-root", "",
		"Messages folder to read attachments from (default ~/Library/Messages); rebase copied Mac paths here",
	)
	importImessageCmd.Flags().BoolVar(
		&importImessageNoAttachments, "no-attachments", false,
		"Do not store attachments to disk (messages and attachment metadata are still imported)",
	)
	importImessageCmd.Flags().Int64Var(
		&importImessageMaxMediaMB, "max-media-mb", 0,
		"maximum attachment size in MiB (0 = configured/default limit)",
	)
	importImessageCmd.Flags().BoolVar(
		&importImessageNoBuildCache, "no-build-cache", false,
		"skip analytics cache refresh after this import",
	)
	rootCmd.AddCommand(importImessageCmd)
}

func tapbackCleanupSource(sources []*store.Source, id int64) (*store.Source, error) {
	if id == 0 {
		return store.SelectImessageSource(sources), nil
	}
	for _, src := range sources {
		if src.ID == id && src.MergedIntoSourceID == 0 {
			return src, nil
		}
	}
	return nil, fmt.Errorf("source %d is not an active Apple Messages source", id)
}

func runTapbackCleanup(ctx context.Context, state *invocation) error {
	open := openReadOnlyStoreForInvocation
	if applyTapbacks || undoTapbacks != "" {
		open = openInitializedStoreForInvocation
	}
	s, closeStore, err := open(ctx, state)
	if err != nil {
		return err
	}
	defer closeStore()
	var changed int64
	if undoTapbacks != "" {
		changed, err = s.UndoTapbacks(ctx, undoTapbacks)
		if err != nil {
			return err
		}
		if changed == 0 {
			fmt.Printf("No hidden messages matched batch %s.\n", undoTapbacks)
			return nil
		}
		fmt.Printf("Restored %d standalone messages. Target reactions are unchanged.\n", changed)
	} else {
		sources, err := s.ListSourcesContext(ctx, sourceTypeAppleMessages)
		if err != nil {
			return err
		}
		src, err := tapbackCleanupSource(sources, tapbackSourceID)
		if err != nil {
			return err
		}
		if src == nil {
			fmt.Println("No iMessage source. 0 messages to hide.")
			return nil
		}
		fmt.Printf("iMessage source %d (%s)\n", src.ID, src.Identifier)
		path, err := resolveChatDBPath(state.cfg.IMessage.DBPath)
		if err != nil {
			return err
		}
		client, err := imessage.NewClient(ctx, path, imessage.WithOwnerHandle(cmp.Or(importImessageMe, state.cfg.IMessage.Me)))
		if err != nil {
			return err
		}
		defer func() { _ = client.Close() }()
		result, err := client.CleanTapbacks(ctx, s, src.ID, !applyTapbacks)
		if err != nil {
			return tapbackApplyError(result, err)
		}
		if result.Unverified {
			fmt.Println("No verified overlap with chat.db. No messages were classified or changed.")
			for _, other := range sources {
				if other.ID != src.ID && other.MergedIntoSourceID == 0 {
					fmt.Printf("To check source %d, use --source-id %d.\n", other.ID, other.ID)
				}
			}
			return nil
		}
		fmt.Println("Counts cover visible standalone reactions found in chat.db. Missing source rows are excluded and unchanged.")
		counts := map[string]int{}
		for _, reason := range result.Outcomes {
			counts[reason]++
		}
		for _, reason := range []string{"final reaction", "matching removal", "superseded"} {
			if n := counts[reason]; n > 0 {
				fmt.Printf("Hide (%s): %d\n", reason, n)
				delete(counts, reason)
			}
		}
		for _, reason := range slices.Sorted(maps.Keys(counts)) {
			fmt.Printf("Keep (%s): %d\n", reason, counts[reason])
		}
		if !applyTapbacks {
			fmt.Printf("Would hide %d standalone messages and keep %d. Run again with --apply to hide them.\n", len(result.MessageIDs), len(result.Outcomes)-len(result.MessageIDs))
			return nil
		}
		batch := "tapbacks-" + time.Now().Format("20060102-150405") + "-" + randomBatchToken()
		changed, err = s.HideTapbacks(ctx, src.ID, result.MessageIDs, batch)
		if err != nil {
			return tapbackApplyError(result, err)
		}
		fmt.Printf("Hid %d standalone messages.\n", changed)
		if changed > 0 {
			fmt.Printf("Undo: msgvault import imessage --clean-tapbacks --undo %s\n", batch)
		}
	}
	if changed > 0 && !importImessageNoBuildCache {
		if err := refreshImessageCache(ctx, state, true); err != nil {
			return fmt.Errorf("visibility changes committed, but analytics refresh failed: %w. After fixing the error, run msgvault build-cache --full-rebuild", err)
		}
	}
	return nil
}

func tapbackApplyError(result imessage.TapbackCleanup, err error) error {
	if result.UpdatedTargets == 0 {
		return err
	}
	return fmt.Errorf("saved reaction data on %d target messages, but no standalone messages were hidden. Fix the error and rerun the same --apply command safely: %w", result.UpdatedTargets, err)
}
