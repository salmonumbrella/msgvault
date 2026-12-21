package fbmessenger

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/store"
)

// errLimitReached signals that ImportOptions.Limit tripped mid-thread so
// the caller should stop importing and not advance the per-thread
// checkpoint past a partially-imported thread.
var errLimitReached = errors.New("fbmessenger: import limit reached")

// errTextBatch distinguishes a failed transaction from a rejected message.
var errTextBatch = errors.New("write text batch")

// fbmessengerCheckpoint is the JSON payload stored in
// sync_runs.cursor_before that records progress through a DYI import so
// a subsequent run can skip already-processed threads. RootDir is
// recorded to guard against a resume attempt against a different export
// directory; ThreadIndex and LastMessageIndex describe the most
// recent committed position.
type fbmessengerCheckpoint struct {
	RootDir          string         `json:"root_dir"`
	ThreadIndex      int            `json:"thread_index"`
	LastMessageIndex int            `json:"last_message_index"`
	ThreadStart      *messageCounts `json:"thread_start,omitempty"`
}

type messageCounts struct {
	Processed int64 `json:"processed"`
	Added     int64 `json:"added"`
}

// ImportOptions configures ImportDYI.
type ImportOptions struct {
	// Me is the importer's own identifier, required to be of the form
	// "<slug>@facebook.messenger". It is stored as the source identifier
	// and used to compute is_from_me.
	Me string
	// RootDir is the DYI export root directory.
	RootDir string
	// Format overrides auto-detection. One of "auto", "json", "html",
	// "both". Empty is treated as "auto".
	Format string
	// AttachmentsDir is the content-addressed attachment storage root.
	// When empty, attachments are not copied to disk but rows are still
	// written with empty storage_path.
	AttachmentsDir string
	// Limit caps the number of messages imported across the whole DYI
	// tree. 0 means no limit.
	Limit int
	// NoResume disables checkpoint-based resume.
	NoResume bool
	// CheckpointEvery is the number of messages between checkpoints.
	// Defaults to 200 when <= 0.
	CheckpointEvery int
	// Logger is the slog logger to use; a discard logger is used when nil.
	Logger *slog.Logger
}

// ImportSummary describes the outcome of a run.
type ImportSummary struct {
	Duration         time.Duration
	ThreadsProcessed int
	// ThreadsSkipped counts whole-thread skips for unparseable
	// message JSON/HTML files that caused the thread to be dropped.
	ThreadsSkipped int64
	// FilesSkipped counts unrecognized sibling files (e.g.
	// message_final.json) that were skipped without aborting the
	// surrounding thread.
	FilesSkipped         int64
	MessagesProcessed    int64
	MessagesAdded        int64
	MessagesSkipped      int64
	ParticipantsResolved int
	AttachmentsFound     int
	AttachmentsStored    int
	ReactionsAdded       int
	FromMeCount          int64
	Errors               int
	HardErrors           bool
	WasResumed           bool
	Paused               bool

	// Keep prior runs out of the per-invocation write limit. A retry
	// replays the whole current thread, even across both export formats.
	restored    messageCounts
	threadStart messageCounts
}

// ImportDYI imports a Facebook Messenger DYI export into the store.
func ImportDYI(ctx context.Context, st *store.Store, opts ImportOptions) (*ImportSummary, error) {
	start := time.Now()
	summary := &ImportSummary{}
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	if opts.CheckpointEvery <= 0 {
		opts.CheckpointEvery = 200
	}
	format := strings.ToLower(opts.Format)
	if format == "" {
		format = formatAuto
	}
	switch format {
	case formatAuto, formatJSON, "html", "both":
		// valid
	default:
		return nil, fmt.Errorf("fbmessenger: unknown --format %q (valid: auto, json, html, both)", format)
	}

	// Validate --me.
	if opts.Me == "" {
		return nil, errors.New("fbmessenger: --me is required")
	}
	if !strings.HasSuffix(opts.Me, "@"+Domain) {
		return nil, fmt.Errorf("fbmessenger: --me must be a <slug>@%s address, got %q", Domain, opts.Me)
	}

	// Check root dir exists early.
	if info, err := os.Stat(opts.RootDir); err != nil {
		return nil, fmt.Errorf("fbmessenger: root dir: %w", err)
	} else if !info.IsDir() {
		return nil, fmt.Errorf("fbmessenger: root is not a directory: %s", opts.RootDir)
	}

	// Resolve absolute root so the checkpoint is comparable across
	// relative invocations.
	absRoot, err := filepath.Abs(opts.RootDir)
	if err != nil {
		return nil, fmt.Errorf("fbmessenger: abs root: %w", err)
	}

	// Create source and start sync run.
	source, err := st.GetOrCreateSource("facebook_messenger", opts.Me)
	if err != nil {
		return nil, fmt.Errorf("fbmessenger: source: %w", err)
	}

	// Resume only a checkpoint whose worker has stopped. StartSync rejects a
	// running sync, so a live worker cannot be replaced by this import.
	var (
		startThreadIdx int
		cp             store.Checkpoint
	)
	if !opts.NoResume {
		prev, err := st.GetLatestCheckpointedSync(source.ID)
		if err != nil && !errors.Is(err, store.ErrSyncRunNotFound) {
			return nil, fmt.Errorf("fbmessenger: check checkpointed sync: %w", err)
		}
		if prev != nil && prev.CursorBefore.Valid && prev.CursorBefore.String != "" {
			var prior fbmessengerCheckpoint
			if err := json.Unmarshal([]byte(prev.CursorBefore.String), &prior); err == nil {
				if prior.RootDir != "" && prior.RootDir != absRoot {
					return nil, fmt.Errorf(
						"fbmessenger: checkpointed import is for a different root (%q), not %q; rerun with --no-resume to start fresh",
						prior.RootDir, absRoot,
					)
				}
				// Replay the entire thread, including both formats. Older
				// boundary cursors only have totals on the sync run.
				startThreadIdx = prior.ThreadIndex
				summary.WasResumed = true
				if prior.ThreadStart != nil {
					summary.restored = *prior.ThreadStart
				} else if startThreadIdx > 0 {
					// Legacy cursors used zero for a thread boundary. For a
					// partial thread, estimate its prefix from the zero-based
					// index since no per-thread skip counts were recorded.
					var replay int64
					if prior.LastMessageIndex > 0 {
						replay = int64(prior.LastMessageIndex) + 1
					}
					summary.restored.Processed = max(0, prev.MessagesProcessed-replay)
					summary.restored.Added = max(0, prev.MessagesAdded-replay)
				}
				cp.PageToken = prev.CursorBefore.String
				logger.Info("fbmessenger: resuming import",
					"root", absRoot,
					"thread_index", startThreadIdx,
					"processed", prev.MessagesProcessed,
				)
			}
		}
	}

	syncID, err := st.StartSync(source.ID, "import-messenger")
	if err != nil {
		return nil, fmt.Errorf("fbmessenger: start sync: %w", err)
	}
	st = st.ScopedToSync(source.ID, syncID)
	var syncErr error
	defer func() {
		// Report committed neighbors even when the cursor must stay put.
		summary.setCheckpointCounts(&cp)
		summary.MessagesProcessed = cp.MessagesProcessed
		summary.MessagesAdded = cp.MessagesAdded
		switch {
		case syncErr != nil:
			_ = st.InterruptSyncWithCheckpoint(ctx, syncID, syncErr, &cp)
		case summary.Paused:
			_ = st.PauseSyncWithCheckpoint(ctx, syncID, &cp)
		default:
			_ = st.CompleteSync(syncID, "")
		}
	}()

	// Pre-create label taxonomy.
	labelIDs := make(map[string]int64)
	parentLabelID, err := st.EnsureLabel(ctx, source.ID, "messenger", "Messenger", "folder")
	if err != nil {
		syncErr = err
		return nil, fmt.Errorf("fbmessenger: ensure parent label: %w", err)
	}
	labelIDs["Messenger"] = parentLabelID
	for _, pair := range sectionLabelNames() {
		lid, err := st.EnsureLabel(ctx, source.ID, pair.id, pair.name, "folder")
		if err != nil {
			syncErr = err
			return nil, fmt.Errorf("fbmessenger: ensure label %s: %w", pair.name, err)
		}
		labelIDs[pair.name] = lid
	}

	// Seed the self participant so even an empty import leaves a trace.
	meAddr := mime.Address{Name: "", Email: opts.Me, Domain: Domain}
	if _, err := st.EnsureParticipantsBatch(ctx, []mime.Address{meAddr}); err != nil {
		syncErr = err
		return nil, fmt.Errorf("fbmessenger: seed self participant: %w", err)
	}
	meLocal := StripDomain(opts.Me)

	// Discover threads.
	threads, err := Discover(absRoot)
	if err != nil {
		syncErr = err
		return nil, fmt.Errorf("fbmessenger: discover: %w", err)
	}

	// Guard against a checkpoint that points past the current list
	// (e.g. export shrunk); fall through to a full scan in that
	// case since the source_message_id upsert will dedupe.
	if startThreadIdx < 0 || startThreadIdx > len(threads) {
		logger.Warn("fbmessenger: checkpoint thread_index out of range; restarting full scan",
			"checkpoint", startThreadIdx, "threads", len(threads))
		startThreadIdx = 0
		summary.WasResumed = false
		summary.restored = messageCounts{}
	}
	summary.threadStart = summary.restored
	if !opts.NoResume {
		// A rejection can precede the very first periodic checkpoint.
		token, err := json.Marshal(fbmessengerCheckpoint{
			RootDir: absRoot, ThreadIndex: startThreadIdx, ThreadStart: &summary.threadStart,
		}, json.Deterministic(true))
		if err != nil {
			syncErr = err
			return summary, err
		}
		cp.PageToken = string(token)
	}

	// Threads written before a failure or cancel stay committed, so refresh
	// their conversation statistics on every return from here, even when the
	// import is stopping. This runs before the sync run is finalized.
	defer func() {
		if err := st.RecomputeConversationStatsContext(context.WithoutCancel(ctx), source.ID); err != nil {
			logger.Warn("fbmessenger: recompute stats", "err", err)
		}
	}()

	for threadIdx, td := range threads {
		if threadIdx < startThreadIdx {
			continue
		}
		if ctx.Err() != nil {
			syncErr = ctx.Err()
			return summary, ctx.Err()
		}
		if opts.Limit > 0 && summary.MessagesAdded+cp.MessagesUpdated >= int64(opts.Limit) {
			break
		}
		effective := td.Format
		// E2EE threads bypass the format filter entirely.
		if effective != "e2ee_json" {
			switch format {
			case formatJSON:
				if effective == "html" {
					continue
				}
				effective = formatJSON
			case "html":
				if effective == formatJSON {
					continue
				}
				effective = "html"
			case "both":
				// Keep as-is; "both" threads get both parsed.
			case formatAuto:
				if effective == "both" {
					effective = formatJSON
				}
			}
		}

		summary.ThreadsProcessed++
		err := importThread(ctx, st, source.ID, td, effective, format, opts, labelIDs, meLocal, logger, summary, syncID, absRoot, threadIdx, &cp)
		if err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				syncErr = err
				return summary, err
			}
			if errors.Is(err, errLimitReached) {
				// A shorter retry may stop before reaching a rejected write.
				// Keep this thread resumable until it has been replayed.
				summary.Paused = summary.WasResumed && !summary.HardErrors
				break
			}
			summary.Errors++
			summary.HardErrors = true
			if errors.Is(err, errTextBatch) {
				// Completing the sync would invalidate the last committed checkpoint.
				syncErr = err
				return summary, err
			}
			logger.Warn("fbmessenger: thread failed", "thread", td.Name, "err", err)
			// Don't advance the checkpoint on a hard thread error.
			// source_message_id dedup makes retry safe on the next
			// run, so a transient failure (DB lock, I/O blip) self-
			// heals. If the error is persistent the user will see
			// HardErrors=true and can rerun with --no-resume.
			continue
		}
		// Persist per-thread checkpoint so resume can skip fully
		// committed threads. Advance ThreadIndex to threadIdx+1
		// because this thread is now fully processed.
		if !opts.NoResume && !summary.HardErrors {
			summary.threadStart = summary.totals()
			_ = saveFbmessengerCheckpoint(st, syncID, absRoot, threadIdx+1, 0, &cp, summary)
		}
	}

	// Keep the last good checkpoint even when later threads succeeded.
	if summary.HardErrors {
		syncErr = errors.New("fbmessenger: incomplete import, retry skipped writes")
	}
	summary.Duration = time.Since(start)
	return summary, syncErr
}

// sectionLabelNames returns the section label name mapping.
type sectionLabel struct {
	section, id, name string
}

func sectionLabelNames() []sectionLabel {
	return []sectionLabel{
		{"inbox", "messenger:inbox", "Messenger / Inbox"},
		{"archived_threads", "messenger:archived", "Messenger / Archived"},
		{"filtered_threads", "messenger:filtered", "Messenger / Filtered"},
		{"message_requests", "messenger:requests", "Messenger / Requests"},
		{"e2ee_cutover", "messenger:e2ee", "Messenger / E2EE"},
	}
}

func sectionLabelName(section string) string {
	for _, p := range sectionLabelNames() {
		if p.section == section {
			return p.name
		}
	}
	return "Messenger / Other"
}

// importThread imports one ThreadDir per effective format.
func importThread(
	ctx context.Context,
	st *store.Store,
	sourceID int64,
	td ThreadDir,
	effective, requested string,
	opts ImportOptions,
	labelIDs map[string]int64,
	meLocal string,
	logger *slog.Logger,
	summary *ImportSummary,
	syncID int64,
	absRoot string,
	threadIdx int,
	cp *store.Checkpoint,
) error {
	// Decide which parsers to run.
	type parsedPair struct {
		thread *Thread
		prefix string // "" for json, "html_" for html under "both"
	}
	var toImport []parsedPair

	runJSON := func(prefix string) error {
		th, err := ParseJSONThread(opts.RootDir, td.Path)
		if err != nil {
			if errors.Is(err, ErrCorruptJSON) {
				summary.ThreadsSkipped++
				logger.Warn("fbmessenger: corrupt json, skipping", "thread", td.Name, "err", err)
				return nil
			}
			return err
		}
		if len(th.BadSiblings) > 0 {
			summary.FilesSkipped += int64(len(th.BadSiblings))
			logger.Warn("fbmessenger: skipping unrecognized sibling files",
				"thread", td.Name, "files", th.BadSiblings)
		}
		th.Section = td.Section
		toImport = append(toImport, parsedPair{thread: th, prefix: prefix})
		return nil
	}
	runHTML := func(prefix string) error {
		th, err := ParseHTMLThread(opts.RootDir, td.Path)
		if err != nil {
			return err
		}
		th.Section = td.Section
		toImport = append(toImport, parsedPair{thread: th, prefix: prefix})
		return nil
	}

	runE2EE := func() error {
		th, err := ParseE2EEJSONFile(opts.RootDir, td.FilePath)
		if err != nil {
			if errors.Is(err, ErrCorruptJSON) {
				summary.ThreadsSkipped++
				logger.Warn("fbmessenger: corrupt e2ee json, skipping", "thread", td.Name, "err", err)
				return nil
			}
			if errors.Is(err, ErrNotE2EEThread) {
				// Not a thread (e.g. a DYI metadata file Facebook
				// added that isn't in the allowlist). Silently skip.
				return nil
			}
			return err
		}
		th.Section = td.Section
		toImport = append(toImport, parsedPair{thread: th, prefix: ""})
		return nil
	}

	switch {
	case td.Format == "e2ee_json":
		if err := runE2EE(); err != nil {
			return err
		}
	case requested == "both" && td.Format == "both":
		if err := runJSON(""); err != nil {
			return err
		}
		if err := runHTML("html_"); err != nil {
			return err
		}
	case effective == formatJSON:
		if err := runJSON(""); err != nil {
			return err
		}
	case effective == "html":
		if err := runHTML(""); err != nil {
			return err
		}
	}

	for _, pair := range toImport {
		if err := writeThreadToStore(ctx, st, sourceID, td, pair.thread, pair.prefix, opts, labelIDs, meLocal, logger, summary, syncID, absRoot, threadIdx, cp); err != nil {
			return err
		}
	}
	return nil
}

func writeThreadToStore(
	ctx context.Context,
	st *store.Store,
	sourceID int64,
	td ThreadDir,
	thread *Thread,
	prefix string,
	opts ImportOptions,
	labelIDs map[string]int64,
	meLocal string,
	logger *slog.Logger,
	summary *ImportSummary,
	syncID int64,
	absRoot string,
	threadIdx int,
	cp *store.Checkpoint,
) error {
	// Ensure conversation. Use section-qualified name so threads with
	// the same basename in different sections (e.g. inbox vs archived)
	// don't collide.
	threadKey := td.Section + "/" + td.Name
	convID, err := st.EnsureConversationWithTypeContext(ctx, sourceID, threadKey, thread.ConvType, thread.Title)
	if err != nil {
		return fmt.Errorf("ensure conversation: %w", err)
	}

	// Build participant address map for this thread.
	addrs := make([]mime.Address, 0, len(thread.Participants)+1)
	addrs = append(addrs, mime.Address{Name: "", Email: opts.Me, Domain: Domain})
	for _, p := range thread.Participants {
		addrs = append(addrs, Address(p.Name))
	}
	partIDs, err := st.EnsureParticipantsBatch(ctx, addrs)
	if err != nil {
		return fmt.Errorf("ensure participants: %w", err)
	}
	summary.ParticipantsResolved += len(partIDs)

	// Map display name → participant ID and email for this thread.
	nameToID := make(map[string]int64)
	nameToEmail := make(map[string]string)
	for _, p := range thread.Participants {
		addr := Address(p.Name)
		nameToID[p.Name] = partIDs[addr.Email]
		nameToEmail[p.Name] = addr.Email
	}
	meID := partIDs[opts.Me]
	// Ensure all participants (incl. self) are linked to the conversation.
	_ = st.EnsureConversationParticipantContext(ctx, convID, meID, "member")
	for _, pid := range nameToID {
		_ = st.EnsureConversationParticipantContext(ctx, convID, pid, "member")
	}

	// Determine label IDs for this thread.
	var labels []int64
	for _, name := range []string{"Messenger", sectionLabelName(td.Section)} {
		if id := labelIDs[name]; id != 0 {
			labels = append(labels, id)
		}
	}
	onFTSError := func(err error) error {
		logger.Warn("fbmessenger: upsert fts", "err", err)
		return nil
	}

	// Raw bytes format tag.
	rawFormat := "fbmessenger_" + thread.Format

	keyPrefix := threadKey + "__" + prefix
	assigned, preserve, err := assignMessageKeys(ctx, st, sourceID, convID, keyPrefix, thread.Format, thread.Messages)
	if err != nil {
		return err
	}

	checkpointDue := func(added int64) bool {
		return !opts.NoResume && !summary.HardErrors && added%int64(opts.CheckpointEvery) == 0
	}
	checkpoint := func(index int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if index >= 0 && checkpointDue(summary.MessagesAdded) {
			_ = saveFbmessengerCheckpoint(st, syncID, absRoot, threadIdx, index, cp, summary)
		}
		return nil
	}

	// Keep participant resolution and attachment I/O outside the source lock.
	// Snapshot recipients as we go: later messages may add missing senders.
	var batch []textWrite
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		next := *summary
		last := -1
		err := st.WithSourceWriteTxContext(ctx, sourceID, func(txCtx context.Context) error {
			for i := range batch {
				if err := txCtx.Err(); err != nil {
					return err
				}
				item := &batch[i]
				itemErr, txErr := st.WithSourceWriteSavepoint(txCtx, func() error {
					return item.persist(txCtx, st, labels)
				})
				if txErr != nil {
					return txErr
				}
				if itemErr != nil {
					next.Errors++
					next.MessagesSkipped++
					// Resume must retry this thread even if its neighbors commit.
					next.HardErrors = true
					logger.Warn("fbmessenger: skip text message", "index", item.message.Index, "err", itemErr)
					continue
				}
				next.MessagesAdded++
				if item.data.Message.IsFromMe {
					next.FromMeCount++
				}
				next.ReactionsAdded += len(item.actorIDs)
				last = item.message.Index
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%w: %w", errTextBatch, err)
		}
		*summary = next
		batch = batch[:0]
		return checkpoint(last)
	}

	for mi, m := range thread.Messages {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if opts.Limit > 0 && summary.MessagesAdded+cp.MessagesUpdated >= int64(opts.Limit) {
			return errLimitReached
		}
		if len(m.Attachments) > 0 {
			if err := flush(); err != nil {
				return err
			}
		}
		summary.MessagesProcessed++
		if preserve[mi] {
			continue
		}

		// Resolve sender.
		senderName := m.SenderName
		senderID := sql.NullInt64{}
		isFromMe := false
		if senderName != "" {
			if id, ok := nameToID[senderName]; ok {
				senderID = sql.NullInt64{Int64: id, Valid: true}
			} else {
				// Participant not in the thread's participants list;
				// synthesize.
				addr := Address(senderName)
				m2, err := st.EnsureParticipantsBatch(ctx, []mime.Address{addr})
				if err == nil {
					if id, ok := m2[addr.Email]; ok {
						senderID = sql.NullInt64{Int64: id, Valid: true}
						nameToID[senderName] = id
						nameToEmail[senderName] = addr.Email
						_ = st.EnsureConversationParticipantContext(ctx, convID, id, "member")
					}
				}
			}
		}
		if senderName != "" {
			if Slug(senderName) == meLocal {
				isFromMe = true
				senderID = sql.NullInt64{Int64: meID, Valid: true}
			}
		}

		srcMsgID := assigned[mi]

		// If we couldn't resolve a sender this run but a previous import
		// of the same message already recorded one, preserve it — the
		// UpsertMessage UPDATE path unconditionally overwrites sender_id
		// with the incoming value, which would nullify valid prior data.
		// Also rehydrate the sender's display name and email so
		// downstream writes to message_recipients("from") and FTS don't
		// clobber the prior display-name / from-address with empty
		// strings derived from an unresolved current-run senderName.
		if !senderID.Valid {
			var priorID sql.NullInt64
			var priorName, priorEmail sql.NullString
			var priorIsFromMe bool
			// COALESCE onto message_recipients.display_name because the
			// seeded self (--me) participant is created with an empty
			// display_name; falling back to what we wrote on the prior
			// import preserves the sender label for self-authored rows.
			err := st.DB().QueryRowContext(
				ctx,
				st.Rebind(`SELECT m.sender_id, m.is_from_me,
					COALESCE(NULLIF(p.display_name, ''),
						(SELECT mr.display_name FROM message_recipients mr
						 WHERE mr.message_id = m.id AND mr.recipient_type = 'from'
						 LIMIT 1)),
					p.email_address
				 FROM messages m
				 LEFT JOIN participants p ON p.id = m.sender_id
				 WHERE m.source_id = ? AND m.source_message_id = ?`),
				sourceID, srcMsgID,
			).Scan(&priorID, &priorIsFromMe, &priorName, &priorEmail)
			if err == nil && priorID.Valid {
				senderID = priorID
				isFromMe = priorIsFromMe
				if priorName.Valid && priorName.String != "" {
					senderName = priorName.String
					nameToID[senderName] = priorID.Int64
					if priorEmail.Valid {
						nameToEmail[senderName] = priorEmail.String
					}
				}
				// Re-link the rehydrated participant into the
				// conversation. Older DBs affected by the
				// pre-fix synthesized-sender bug have a valid
				// messages.sender_id but no matching
				// conversation_participants row; this repairs
				// them on re-import.
				_ = st.EnsureConversationParticipantContext(ctx, convID, priorID.Int64, "member")
			}
		}

		snippet := buildSnippet(m.Body)
		msgRow := &store.Message{
			ConversationID:  convID,
			SourceID:        sourceID,
			SourceMessageID: srcMsgID,
			MessageType:     "fbmessenger",
			SentAt:          sql.NullTime{Time: m.SentAt, Valid: !m.SentAt.IsZero()},
			ReceivedAt:      sql.NullTime{Time: m.SentAt, Valid: !m.SentAt.IsZero()},
			SenderID:        senderID,
			IsFromMe:        isFromMe,
			Snippet:         sql.NullString{String: snippet, Valid: snippet != ""},
			SizeEstimate:    int64(len(m.Body)),
			HasAttachments:  len(m.Attachments) > 0,
			AttachmentCount: len(m.Attachments),
		}
		var toIDs []int64
		var toNames []string
		seenPID := make(map[int64]bool)
		if senderID.Valid {
			seenPID[senderID.Int64] = true
		}
		sortedNames := make([]string, 0, len(nameToID))
		for name := range nameToID {
			sortedNames = append(sortedNames, name)
		}
		sort.Strings(sortedNames)
		for _, name := range sortedNames {
			pid := nameToID[name]
			if seenPID[pid] {
				continue
			}
			seenPID[pid] = true
			toIDs = append(toIDs, pid)
			toNames = append(toNames, name)
		}
		// If message is from someone else, ensure self is in "to".
		if !isFromMe && !seenPID[meID] {
			toIDs = append(toIDs, meID)
			toNames = append(toNames, "")
			seenPID[meID] = true
		}
		fromAddr := ""
		if senderID.Valid {
			fromAddr = nameToEmail[senderName]
			if isFromMe {
				fromAddr = opts.Me
			}
		}
		toAddr := strings.Join(nameToEmailsList(nameToEmail, opts.Me, senderName), " ")

		data := store.MessagePersistData{
			Message:        msgRow,
			BodyText:       sql.NullString{String: m.Body, Valid: m.Body != ""},
			PreserveLabels: true,
			FTS:            &store.FTSDoc{Subject: thread.Title, Body: m.Body, FromAddr: fromAddr, ToAddrs: toAddr},
			OnFTSError:     onFTSError,
		}
		if senderID.Valid {
			data.Recipients = append(data.Recipients, store.RecipientSet{
				Type: "from", ParticipantIDs: []int64{senderID.Int64}, DisplayNames: []string{senderName},
			})
		}
		data.Recipients = append(data.Recipients, store.RecipientSet{Type: "to", ParticipantIDs: toIDs, DisplayNames: toNames})
		if mi == 0 {
			data.RawMIME = thread.RawBytes
			data.RawFormat = rawFormat
		}
		if len(m.Attachments) > 0 {
			if err := writeMedia(ctx, st, m, &data, labels, opts.AttachmentsDir, logger, summary); err != nil {
				summary.Errors++
				summary.MessagesSkipped++
				summary.HardErrors = true
				logger.Warn("fbmessenger: upsert message", "err", err)
				continue
			}
			if err := checkpoint(m.Index); err != nil {
				return err
			}
			continue
		}
		item := textWrite{message: m, data: data}
		if len(m.Reactions) > 0 {
			actors := make([]mime.Address, len(m.Reactions))
			for i, r := range m.Reactions {
				actors[i] = Address(r.Actor)
			}
			ids, err := st.EnsureParticipantsBatch(ctx, actors)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				summary.Errors++
				summary.MessagesSkipped++
				summary.HardErrors = true
				logger.Warn("fbmessenger: resolve reactions", "err", err)
				continue
			}
			for _, actor := range actors {
				item.actorIDs = append(item.actorIDs, ids[actor.Email])
			}
		}
		batch = append(batch, item)
		const maxTextBatch = 200
		pending := summary.MessagesAdded + int64(len(batch))
		atLimit := opts.Limit > 0 && pending+cp.MessagesUpdated >= int64(opts.Limit)
		if len(batch) >= maxTextBatch || atLimit || checkpointDue(pending) {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return ctx.Err()
}

type textWrite struct {
	message  Message
	data     store.MessagePersistData
	actorIDs []int64
}

func (item *textWrite) persist(ctx context.Context, st *store.Store, labels []int64) error {
	id, err := st.PersistMessageContext(ctx, &item.data)
	if err != nil {
		return err
	}
	if err := st.AddMessageLabels(ctx, id, labels); err != nil {
		return fmt.Errorf("add labels: %w", err)
	}
	for i, r := range item.message.Reactions {
		pid := item.actorIDs[i]
		if err := st.UpsertReaction(ctx, id, pid, "emoji", r.Reaction, item.message.SentAt); err != nil {
			return fmt.Errorf("upsert reaction: %w", err)
		}
	}
	return nil
}

// Media keeps its best-effort writes outside the text transaction.
func writeMedia(ctx context.Context, st *store.Store, m Message, data *store.MessagePersistData, labels []int64, dir string, logger *slog.Logger, summary *ImportSummary) error {
	id, err := st.UpsertMessageContext(ctx, data.Message)
	if err != nil {
		return err
	}
	summary.MessagesAdded++
	if data.Message.IsFromMe {
		summary.FromMeCount++
	}
	if err := st.UpsertMessageBodyContext(ctx, id, data.BodyText, data.BodyHTML); err != nil {
		summary.Errors++
		logger.Warn("fbmessenger: upsert body", "err", err)
	}
	if len(data.RawMIME) > 0 {
		if err := st.UpsertMessageRawWithFormatContext(ctx, id, data.RawMIME, data.RawFormat); err != nil {
			logger.Warn("fbmessenger: upsert raw", "err", err)
		}
	}
	for _, rs := range data.Recipients {
		if err := st.ReplaceMessageRecipientsContext(ctx, id, rs.Type, rs.ParticipantIDs, rs.DisplayNames); err != nil {
			logger.Warn("fbmessenger: replace recipients", "type", rs.Type, "err", err)
		}
	}
	for _, labelID := range labels {
		_ = st.LinkMessageLabel(ctx, id, labelID)
	}
	writeAttachments(ctx, st, id, m.Attachments, dir, logger, summary)
	for _, r := range m.Reactions {
		actor := Address(r.Actor)
		ids, err := st.EnsureParticipantsBatch(ctx, []mime.Address{actor})
		if err != nil {
			continue
		}
		if pid := ids[actor.Email]; pid != 0 && st.UpsertReaction(ctx, id, pid, "emoji", r.Reaction, m.SentAt) == nil {
			summary.ReactionsAdded++
		}
	}
	doc := data.FTS
	if err := st.UpsertFTSContext(ctx, id, doc.Subject, doc.Body, doc.FromAddr, doc.ToAddrs, ""); err != nil {
		logger.Warn("fbmessenger: upsert fts", "err", err)
	}
	return nil
}

func writeAttachments(ctx context.Context, st *store.Store, messageID int64, attachments []Attachment, dir string, logger *slog.Logger, summary *ImportSummary) {
	for ai := range attachments {
		att := attachments[ai]
		summary.AttachmentsFound++
		storagePath, contentHash, size := handleAttachment(ctx, att, dir)
		if storagePath != "" {
			summary.AttachmentsStored++
		}
		syntheticHash := fbAttachmentHash(att, ai)
		hash := contentHash
		storedContent := storagePath != "" && contentHash != ""
		existingContentHash := contentHash
		if !storedContent && existingContentHash == "" {
			existingContentHash = hashAttachmentSource(att)
		}
		if !storedContent {
			stored, err := hasStoredAttachment(ctx, st, messageID, existingContentHash, syntheticHash)
			if err != nil {
				logger.Warn("fbmessenger: check stored attachment", "err", err)
			} else if stored {
				if err := deleteLegacyHashlessAttachment(ctx, st, messageID); err != nil {
					logger.Warn("fbmessenger: delete legacy hashless attachment", "err", err)
				}
				if err := deleteSyntheticPlaceholderAttachment(ctx, st, messageID, syntheticHash); err != nil {
					logger.Warn("fbmessenger: delete synthetic attachment placeholder", "err", err)
				}
				continue
			}
		}
		if !storedContent {
			hash = syntheticHash
		} else if err := deleteFailedStoredAttachment(ctx, st, messageID, contentHash); err != nil {
			logger.Warn("fbmessenger: delete failed stored attachment", "err", err)
		}
		role := store.AttachmentRoleStandalone
		roleSource := store.AttachmentRoleSourceImporterSemantics
		if att.Kind == "sticker" {
			role = store.AttachmentRoleSticker
			roleSource = store.AttachmentRoleSourceProviderExplicit
		}
		if err := st.UpsertAttachmentRecord(ctx, messageID, store.AttachmentWrite{
			Filename: att.Filename, MIMEType: att.MimeType, StoragePath: storagePath,
			ContentHash: hash, Size: int64(size), SourceAttachmentID: att.URI,
			MediaType: att.Kind, Role: role, RoleSource: roleSource,
			SourcePartKey: syntheticHash,
		}); err != nil {
			logger.Warn("fbmessenger: upsert attachment", "err", err)
			continue
		}
		if err := deleteLegacyHashlessAttachment(ctx, st, messageID); err != nil {
			logger.Warn("fbmessenger: delete legacy hashless attachment", "err", err)
		}
		if storedContent {
			if err := deleteSyntheticPlaceholderAttachment(ctx, st, messageID, syntheticHash); err != nil {
				logger.Warn("fbmessenger: delete synthetic attachment placeholder", "err", err)
			}
		} else if contentHash != "" {
			if err := deleteFailedStoredAttachment(ctx, st, messageID, contentHash); err != nil {
				logger.Warn("fbmessenger: delete failed stored attachment", "err", err)
			}
		} else if err := deleteFailedStoredAttachmentByMetadata(ctx, st, messageID, att.Filename, att.MimeType); err != nil {
			logger.Warn("fbmessenger: delete failed stored attachment", "err", err)
		}
	}
}

// saveFbmessengerCheckpoint marshals a fbmessengerCheckpoint JSON blob
// into sync_runs.cursor_before along with the counter fields.
func saveFbmessengerCheckpoint(
	st *store.Store, syncID int64,
	absRoot string, threadIdx int, lastMsgIdx int,
	cp *store.Checkpoint, summary *ImportSummary,
) error {
	b, err := json.Marshal(fbmessengerCheckpoint{
		RootDir:          absRoot,
		ThreadIndex:      threadIdx,
		LastMessageIndex: lastMsgIdx,
		ThreadStart:      &summary.threadStart,
	}, json.Deterministic(true))
	if err != nil {
		return fmt.Errorf("marshal fbmessenger checkpoint: %w", err)
	}
	cp.PageToken = string(b)
	summary.setCheckpointCounts(cp)
	return st.UpdateSyncCheckpoint(syncID, cp)
}

func (summary *ImportSummary) totals() messageCounts {
	return messageCounts{
		Processed: summary.restored.Processed + summary.MessagesProcessed,
		Added:     summary.restored.Added + summary.MessagesAdded,
	}
}

func (summary *ImportSummary) setCheckpointCounts(cp *store.Checkpoint) {
	totals := summary.totals()
	cp.MessagesProcessed = totals.Processed
	cp.MessagesAdded = totals.Added
	cp.ErrorsCount = int64(summary.Errors)
}

func nameToEmailsList(m map[string]string, me, skipName string) []string {
	out := make([]string, 0, len(m)+1)
	for name, email := range m {
		if name == skipName {
			continue
		}
		out = append(out, email)
	}
	out = append(out, me)
	return out
}

func buildSnippet(body string) string {
	s := strings.TrimSpace(body)
	if utf8.RuneCountInString(s) > 200 {
		s = string([]rune(s)[:200])
	}
	return s
}

// handleAttachment copies an attachment file into content-addressed
// storage and returns (storagePath, contentHash, size). All zero values
// when the file is missing, unreadable, or no AttachmentsDir is configured.
// Symlinks and non-regular files (devices, sockets, named pipes) are
// rejected: a malicious DYI export could plant a symlink pointing at a
// sensitive local file (e.g. ~/.ssh/id_rsa) and we would otherwise copy
// the target into the attachment store.
func handleAttachment(ctx context.Context, att Attachment, attachmentsDir string) (string, string, int) {
	if attachmentsDir == "" || att.AbsPath == "" {
		return "", "", 0
	}
	rel, contentHash, size, err := export.StoreAttachmentFromPath(ctx, attachmentsDir, att.AbsPath, 0)
	if err != nil {
		// contentHash is set when hashing succeeded but storage failed —
		// preserved so the caller's failed-store bookkeeping still works.
		return "", contentHash, 0
	}
	return rel, contentHash, int(size)
}

func hashAttachmentSource(att Attachment) string {
	if att.AbsPath == "" {
		return ""
	}
	linfo, err := os.Lstat(att.AbsPath)
	if err != nil || !linfo.Mode().IsRegular() {
		return ""
	}
	f, err := os.Open(att.AbsPath)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

const fbSyntheticAttachmentKeyPrefix = "fbmessenger:attachment:"

func deleteLegacyHashlessAttachment(ctx context.Context, st *store.Store, messageID int64) error {
	return st.DeleteLegacyHashlessAttachmentsContext(ctx, messageID)
}

func deleteSyntheticPlaceholderAttachment(
	ctx context.Context, st *store.Store, messageID int64, contentHash string,
) error {
	return st.DeleteUnstoredAttachmentByHashContext(ctx, messageID, contentHash)
}

func deleteFailedStoredAttachment(
	ctx context.Context, st *store.Store, messageID int64, contentHash string,
) error {
	return st.DeleteUnstoredAttachmentByHashContext(ctx, messageID, contentHash)
}

func deleteFailedStoredAttachmentByMetadata(
	ctx context.Context, st *store.Store, messageID int64, filename, mimeType string,
) error {
	return st.DeleteUnstoredAttachmentByMetadataContext(ctx, messageID, filename, mimeType)
}

func hasStoredAttachment(ctx context.Context, st *store.Store, messageID int64, contentHash, sourcePartKey string) (bool, error) {
	var stored bool
	err := st.DB().QueryRowContext(ctx, st.Rebind(`
		SELECT EXISTS (
			SELECT 1
			FROM attachments
			WHERE message_id = ?
			  AND ((? <> '' AND content_hash = ?) OR (? = '' AND source_part_key = ? AND content_hash <> ''))
			  AND storage_path <> ''
		)
	`), messageID, contentHash, contentHash, contentHash, sourcePartKey).Scan(&stored)
	return stored, err
}

// fbAttachmentHash derives a stable synthetic attachment key for an attachment
// that has no real (content-derived) hash — e.g. the file is missing or no
// attachments dir was configured. Without it, UpsertAttachment collapses every
// hashless attachment on a message to a single row. Keyed on the export-relative
// URI (present even when the file is missing), then AbsPath/Filename, with the
// loop index as a last-resort tiebreaker, so re-importing the same export is
// idempotent. The prefix prevents downstream export paths from mistaking it for
// a SHA-256 hash of stored bytes, so storage_path stays empty.
func fbAttachmentHash(att Attachment, idx int) string {
	key := att.URI
	if key == "" {
		key = att.AbsPath
	}
	if key == "" {
		key = att.Filename
	}
	if key == "" {
		key = fmt.Sprintf("idx-%d", idx)
	}
	sum := sha256.Sum256([]byte("fbmessenger\x00" + key))
	return fbSyntheticAttachmentKeyPrefix + hex.EncodeToString(sum[:])
}
