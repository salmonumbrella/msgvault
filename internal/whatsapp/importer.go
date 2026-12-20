package whatsapp

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
)

// Importer handles importing WhatsApp messages into the msgvault store.
type Importer struct {
	store    *store.Store
	progress ImportProgress
}

// NewImporter creates a new WhatsApp importer.
func NewImporter(s *store.Store, progress ImportProgress) *Importer {
	if progress == nil {
		progress = NullProgress{}
	}
	return &Importer{
		store:    s,
		progress: progress,
	}
}

// Import detects the WhatsApp database schema and imports its messages.
func (imp *Importer) Import(ctx context.Context, waDBPath string, opts ImportOptions) (*ImportSummary, error) {
	startTime := time.Now()
	summary := &ImportSummary{}

	waDB, err := openReadOnlyDatabase(ctx, waDBPath)
	if err != nil {
		return nil, fmt.Errorf("open whatsapp db: %w", err)
	}
	defer func() { _ = waDB.Close() }()

	kind, err := detectDatabaseKind(ctx, waDB)
	if err != nil {
		return nil, err
	}
	if kind == databaseKindApple {
		return imp.importApple(ctx, waDB, waDBPath, opts)
	}
	if !opts.After.IsZero() || !opts.Before.IsZero() {
		return nil, errors.New("--after and --before are only supported for Apple ChatStorage.sqlite imports")
	}

	// Keep the detailed Android schema checks for compatibility with the
	// existing importer error handling.
	if err := verifyWhatsAppDB(ctx, waDB); err != nil {
		return nil, err
	}

	// Create or get the WhatsApp source.
	source, err := imp.store.GetOrCreateSource("whatsapp", opts.Phone)
	if err != nil {
		return nil, fmt.Errorf("get or create source: %w", err)
	}

	if opts.DisplayName != "" {
		_ = imp.store.UpdateSourceDisplayNameContext(ctx, source.ID, opts.DisplayName)
	}
	summary.SourceID = source.ID

	// Start a sync run for tracking.
	syncID, err := imp.store.StartSync(source.ID, "whatsapp_import")
	if err != nil {
		return nil, fmt.Errorf("start sync: %w", err)
	}
	scoped := *imp
	scoped.store = imp.store.ScopedToSync(source.ID, syncID)
	imp = &scoped

	// Ensure we complete/fail the sync run on exit.
	var syncErr error
	defer func() {
		if syncErr != nil {
			_ = imp.store.FailSync(syncID, syncErr.Error())
		} else {
			_ = imp.store.CompleteSync(syncID, "")
		}
	}()

	imp.progress.OnStart()

	// Create participant for the phone owner (self).
	selfParticipantID, err := imp.store.EnsureParticipantByPhone(ctx, opts.Phone, opts.DisplayName, "whatsapp")
	if err != nil {
		syncErr = err
		return nil, fmt.Errorf("ensure self participant: %w", err)
	}
	summary.Participants++

	// Fetch all chats from WhatsApp DB.
	chats, err := fetchChats(ctx, waDB)
	if err != nil {
		syncErr = err
		return nil, fmt.Errorf("fetch chats: %w", err)
	}

	// Load lid → phone mapping for resolving "lid" senders.
	lidMap, err := fetchLidMap(ctx, waDB)
	if err != nil {
		syncErr = err
		return nil, fmt.Errorf("fetch lid map: %w", err)
	}

	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = 1000
	}

	// Keep earlier commits reflected in conversation counts even when a later
	// batch fails or cancellation lands between pages.
	refreshStats := sync.OnceFunc(func() {
		if err := imp.store.RecomputeConversationStatsContext(context.WithoutCancel(ctx), source.ID); err != nil {
			imp.progress.OnError(fmt.Errorf("recompute conversation stats: %w", err))
		}
	})
	defer refreshStats()
	totalLimit := opts.Limit

	for _, chat := range chats {
		if ctx.Err() != nil {
			syncErr = ctx.Err()
			return nil, ctx.Err()
		}

		// Check global limit.
		if totalLimit > 0 && summary.MessagesAdded >= int64(totalLimit) {
			break
		}

		summary.ChatsProcessed++

		// Map chat to conversation.
		sourceConvID, convType, title := mapConversation(chat)
		conversationID, err := imp.store.EnsureConversationWithTypeContext(ctx, source.ID, sourceConvID, convType, title)
		if err != nil {
			summary.Errors++
			imp.progress.OnError(fmt.Errorf("ensure conversation %s: %w", sourceConvID, err))
			continue
		}

		imp.progress.OnChatStart(chat.RawString, chatTitle(chat), 0)

		// For direct chats: add the remote participant. Skip non-phone JIDs
		// (e.g. lid:..., broadcast) — NormalizePhone returns "" for those.
		if !isGroupChat(chat) && chat.User != "" {
			if phone := NormalizePhone(chat.User, chat.Server); phone != "" {
				if participantID, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp"); err != nil {
					summary.Errors++
					imp.progress.OnError(fmt.Errorf("ensure participant %s: %w", phone, err))
				} else {
					summary.Participants++
					_ = imp.store.EnsureConversationParticipantContext(ctx, conversationID, participantID, "member")
					_ = imp.store.EnsureConversationParticipantContext(ctx, conversationID, selfParticipantID, "member")
				}
			}
		}

		// For group chats: add all group participants.
		if isGroupChat(chat) {
			members, err := fetchGroupParticipants(ctx, waDB, chat.RawString)
			if err != nil {
				summary.Errors++
				imp.progress.OnError(fmt.Errorf("fetch group participants for %s: %w", sourceConvID, err))
			} else {
				for _, member := range members {
					phone := NormalizePhone(member.MemberUser, member.MemberServer)
					if phone == "" {
						continue // Non-phone JID — skip.
					}
					participantID, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
					if err != nil {
						summary.Errors++
						continue
					}
					summary.Participants++
					role := mapGroupRole(member.Admin)
					_ = imp.store.EnsureConversationParticipantContext(ctx, conversationID, participantID, role)
				}
			}
		}

		// Track resolved sender participant IDs for participant fallback.
		// After the message loop, we ensure each sender is a conversation
		// participant — covers groups where group_participants is empty.
		chatSenderIDs := make(map[int64]struct{})

		// Process messages in batches.
		chatAdded := int64(0)
		afterID := int64(0)

		for {
			if ctx.Err() != nil {
				syncErr = ctx.Err()
				return nil, ctx.Err()
			}

			// Check global limit for this batch.
			remaining := batchSize
			if totalLimit > 0 {
				left := int64(totalLimit) - summary.MessagesAdded
				if left <= 0 {
					break
				}
				if left < int64(remaining) {
					remaining = int(left)
				}
			}

			messages, err := fetchMessages(ctx, waDB, chat.RowID, afterID, remaining)
			if err != nil {
				summary.Errors++
				imp.progress.OnError(fmt.Errorf("fetch messages for chat %s after %d: %w", sourceConvID, afterID, err))
				break
			}

			if len(messages) == 0 {
				break
			}

			// Collect message row IDs for batch media/reaction/quote lookups.
			msgRowIDs := make([]int64, len(messages))
			for i, m := range messages {
				msgRowIDs[i] = m.RowID
			}

			// Batch-fetch media, reactions, and quotes.
			mediaMap, err := fetchMedia(ctx, waDB, msgRowIDs)
			if err != nil {
				summary.Errors++
				imp.progress.OnError(fmt.Errorf("fetch media: %w", err))
				mediaMap = make(map[int64]waMedia)
			}

			reactionMap, err := fetchReactions(ctx, waDB, msgRowIDs)
			if err != nil {
				summary.Errors++
				imp.progress.OnError(fmt.Errorf("fetch reactions: %w", err))
				reactionMap = make(map[int64][]waReaction)
			}

			quotedMap, err := fetchQuotedMessages(ctx, waDB, msgRowIDs)
			if err != nil {
				summary.Errors++
				imp.progress.OnError(fmt.Errorf("fetch quoted messages: %w", err))
				quotedMap = make(map[int64]waQuoted)
			}

			// Resolve identities and copy media before taking the source writer.
			page := *summary
			// Each phone lookup takes the exclusive identity lock in its own
			// transaction. Reuse successful resolutions within this page only.
			participants := make(map[string]int64)
			resolvePhone := func(phone string) (int64, error) {
				if id, ok := participants[phone]; ok {
					return id, nil
				}
				id, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
				if err == nil {
					participants[phone] = id
				}
				return id, err
			}
			prepared := make([]androidMessage, 0, len(messages))
			for _, waMsg := range messages {
				if err := ctx.Err(); err != nil {
					syncErr = err
					return nil, err
				}
				page.MessagesProcessed++
				if isSkippedType(waMsg.MessageType) || waMsg.KeyID == "" {
					page.MessagesSkipped++
					continue
				}
				// Resolve sender.
				var senderID sql.NullInt64
				if waMsg.FromMe == 1 {
					senderID = sql.NullInt64{Int64: selfParticipantID, Valid: true}
				} else if waMsg.SenderServer.Valid && waMsg.SenderServer.String == "lid" {
					// Lid JID — resolve via jid_map before trying NormalizePhone,
					// because lid user strings can be 15 digits and pass E.164
					// validation despite not being real phone numbers.
					phone := resolveLidSender(waMsg.SenderJIDRowID, waMsg.SenderServer.String, lidMap)
					if phone != "" {
						pid, err := resolvePhone(phone)
						if err != nil {
							page.Errors++
							imp.progress.OnError(fmt.Errorf("ensure sender participant %s: %w", phone, err))
						} else {
							senderID = sql.NullInt64{Int64: pid, Valid: true}
						}
					}
				} else if waMsg.SenderUser.Valid && waMsg.SenderUser.String != "" {
					phone := NormalizePhone(waMsg.SenderUser.String, waMsg.SenderServer.String)
					if phone != "" {
						pid, err := resolvePhone(phone)
						if err != nil {
							page.Errors++
							imp.progress.OnError(fmt.Errorf("ensure sender participant %s: %w", phone, err))
						} else {
							senderID = sql.NullInt64{Int64: pid, Valid: true}
						}
					}
				} else if !isGroupChat(chat) && waMsg.FromMe == 0 {
					// In a direct chat, the other person is the sender.
					phone := NormalizePhone(chat.User, chat.Server)
					if phone != "" {
						pid, err := resolvePhone(phone)
						if err == nil {
							senderID = sql.NullInt64{Int64: pid, Valid: true}
						}
					}
				}

				item := androidMessage{
					message: mapMessage(waMsg, conversationID, source.ID, senderID),
					quote:   quotedMap[waMsg.RowID].QuotedKeyID,
				}
				item.raw, err = json.Marshal(waMsg, json.Deterministic(true))
				if err != nil {
					page.Errors++
					imp.progress.OnError(fmt.Errorf("marshal message %s: %w", waMsg.KeyID, err))
					continue
				}
				// Store message body.
				bodyText := sql.NullString{}
				if waMsg.TextData.Valid && waMsg.TextData.String != "" {
					bodyText = waMsg.TextData
				}
				// Check for media caption as additional body text.
				if media, ok := mediaMap[waMsg.RowID]; ok {
					if media.MediaCaption.Valid && media.MediaCaption.String != "" {
						if bodyText.Valid && bodyText.String != "" {
							// Append caption to body.
							bodyText.String += "\n\n" + media.MediaCaption.String
						} else {
							bodyText = media.MediaCaption
						}
					}
				}

				item.body = bodyText
				senderAddr := ""
				if waMsg.FromMe == 1 {
					senderAddr = opts.Phone
				} else if waMsg.SenderServer.Valid && waMsg.SenderServer.String == "lid" {
					senderAddr = resolveLidSender(waMsg.SenderJIDRowID, waMsg.SenderServer.String, lidMap)
				} else if waMsg.SenderUser.Valid {
					senderAddr = NormalizePhone(waMsg.SenderUser.String, waMsg.SenderServer.String)
				}

				item.senderAddr = senderAddr
				if media, ok := mediaMap[waMsg.RowID]; ok {
					item.media = &media
					item.attachment = imp.prepareAndroidAttachment(ctx, media, mapMediaType(waMsg.MessageType), opts)
				}
				// Handle reactions.
				if reactions, ok := reactionMap[waMsg.RowID]; ok {
					for _, r := range reactions {
						reactionValue := mapReaction(r)
						if reactionValue == "" {
							continue
						}

						var reactorID int64
						if r.SenderServer.Valid && r.SenderServer.String == "lid" {
							// Lid JID — resolve via jid_map first.
							phone := resolveLidSender(r.SenderJIDRowID, r.SenderServer.String, lidMap)
							if phone == "" {
								continue
							}
							pid, err := resolvePhone(phone)
							if err != nil {
								page.Errors++
								continue
							}
							reactorID = pid
						} else if r.SenderUser.Valid && r.SenderUser.String != "" {
							phone := NormalizePhone(r.SenderUser.String, r.SenderServer.String)
							if phone == "" {
								continue // Non-phone JID — skip reaction.
							}
							pid, err := resolvePhone(phone)
							if err != nil {
								page.Errors++
								continue
							}
							reactorID = pid
						} else {
							// Self reaction.
							reactorID = selfParticipantID
						}

						item.reactions = append(item.reactions, androidReaction{reactorID, reactionValue, time.Unix(r.Timestamp/1000, 0).UTC()})
					}
				}
				prepared = append(prepared, item)
			}
			failures, err := imp.writeAndroidPage(ctx, source.ID, prepared)
			if err != nil {
				if ctx.Err() != nil {
					err = ctx.Err()
				}
				syncErr = err
				return nil, fmt.Errorf("write WhatsApp batch: %w", err)
			}
			page.Errors += int64(len(failures))
			for i := range prepared {
				item := &prepared[i]
				if !item.written {
					continue
				}
				page.MessagesAdded++
				page.ReactionsAdded += int64(len(item.reactions))
				if item.media != nil {
					page.AttachmentsFound++
				}
				if item.attachment.StoragePath != "" {
					page.MediaCopied++
				}
				if item.message.SenderID.Valid {
					chatSenderIDs[item.message.SenderID.Int64] = struct{}{}
				}
			}
			chatAdded += page.MessagesAdded - summary.MessagesAdded

			*summary = page
			afterID = messages[len(messages)-1].RowID
			for _, failure := range failures {
				imp.progress.OnError(failure)
				// Reply and media metadata failures still fail the sync.
				// Finish accounting for the committed siblings first.
				if errors.Is(failure, errLinkReply) || errors.Is(failure, errMediaMetadata) {
					syncErr = failure
				}
			}

			// Update sync run progress counters (for monitoring, not resume).
			// Resume is not implemented yet — re-running is safe due to upsert dedup.
			_ = imp.store.UpdateSyncCheckpoint(syncID, &store.Checkpoint{
				MessagesProcessed: summary.MessagesProcessed,
				MessagesAdded:     summary.MessagesAdded,
			})

			imp.progress.OnProgress(summary.MessagesProcessed, summary.MessagesAdded, summary.MessagesSkipped)

			if syncErr != nil {
				return nil, syncErr
			}
			// If we got fewer than requested, we've finished this chat.
			if len(messages) < remaining {
				break
			}
		}

		// Participant fallback: ensure every resolved sender is a conversation
		// participant. Covers groups where group_participants is empty (newer
		// WhatsApp versions) and any senders discovered via lid resolution.
		for pid := range chatSenderIDs {
			_ = imp.store.EnsureConversationParticipantContext(ctx, conversationID, pid, "member")
		}
		// Always include self as participant.
		_ = imp.store.EnsureConversationParticipantContext(ctx, conversationID, selfParticipantID, "member")

		imp.progress.OnChatComplete(chat.RawString, chatAdded)
	}
	refreshStats()
	// A cancel during the last chat's queries or writes ends its loops as
	// errors, past the cancellation checks above. Report it so the run is
	// not recorded as completed.
	if err := ctx.Err(); err != nil {
		syncErr = err
		return nil, err
	}

	summary.Duration = time.Since(startTime)
	imp.progress.OnComplete(summary)

	return summary, nil
}

// handleMediaFile attempts to find and copy a media file to content-addressed storage.
// Returns (storagePath, contentHash, storedSize). All are empty or zero if the
// file is not found.
func (imp *Importer) handleMediaFile(ctx context.Context, media waMedia, opts ImportOptions) (string, string, int64) {
	if opts.MediaDir == "" || opts.AttachmentsDir == "" || !media.FilePath.Valid || media.FilePath.String == "" {
		return "", "", 0
	}

	mediaDir := opts.MediaDir

	// Sanitize the path from the WhatsApp DB (untrusted data).
	relPath := filepath.Clean(media.FilePath.String)

	// Reject absolute paths — the DB should only contain relative paths.
	if filepath.IsAbs(relPath) {
		relPath = filepath.Base(relPath)
	}

	// Reject directory traversal.
	if relPath == ".." || strings.HasPrefix(relPath, ".."+string(filepath.Separator)) {
		relPath = filepath.Base(relPath)
	}

	// Build candidate path and verify it stays within mediaDir.
	fullPath := filepath.Join(mediaDir, relPath)
	absMediaDir, err := filepath.Abs(mediaDir)
	if err != nil {
		return "", "", 0
	}
	absFullPath, err := filepath.Abs(fullPath)
	if err != nil {
		return "", "", 0
	}
	if !strings.HasPrefix(absFullPath, absMediaDir+string(filepath.Separator)) && absFullPath != absMediaDir {
		// Path escapes mediaDir — fall back to base filename only.
		fullPath = filepath.Join(mediaDir, filepath.Base(relPath))
		absFullPath, _ = filepath.Abs(fullPath)
		if !strings.HasPrefix(absFullPath, absMediaDir+string(filepath.Separator)) {
			return "", "", 0
		}
	}

	// Check file exists.
	info, err := os.Stat(fullPath)
	if err != nil {
		// Try just the filename as fallback.
		fullPath = filepath.Join(mediaDir, filepath.Base(relPath))
		info, err = os.Stat(fullPath)
		if err != nil {
			return "", "", 0
		}
	}

	// Enforce max file size to prevent OOM.
	maxSize := opts.MaxMediaFileSize
	if maxSize <= 0 {
		maxSize = 100 * 1024 * 1024 // 100MB default
	}
	if info.Size() > maxSize {
		return "", "", 0
	}

	relStoragePath, contentHash, storedSize, err := export.StoreAttachmentFromPath(
		ctx,
		opts.AttachmentsDir, fullPath, maxSize)
	if err != nil {
		// contentHash is non-empty when hashing succeeded but storage failed;
		// callers use it to attach metadata to the unstored attachment row.
		return "", contentHash, 0
	}
	return relStoragePath, contentHash, storedSize
}

// updateAttachmentMetadata updates media-specific metadata on an attachment record.
func (imp *Importer) updateAttachmentMetadata(
	ctx context.Context, messageID int64, contentHash, mediaType string, media waMedia,
) error {
	var width, height, durationMS sql.NullInt64
	if media.Width.Valid && media.Width.Int64 > 0 {
		width = media.Width
	}
	if media.Height.Valid && media.Height.Int64 > 0 {
		height = media.Height
	}
	if media.MediaDuration.Valid && media.MediaDuration.Int64 > 0 {
		// WhatsApp stores duration in seconds; msgvault uses milliseconds.
		durationMS = sql.NullInt64{Int64: media.MediaDuration.Int64 * 1000, Valid: true}
	}

	return imp.store.UpdateAttachmentMediaMetadataContext(
		ctx, messageID, contentHash, mediaType, width, height, durationMS)
}

// verifyWhatsAppDB checks that the database looks like a WhatsApp msgstore.db.
func verifyWhatsAppDB(ctx context.Context, db *sql.DB) error {
	// Check for the 'message' table with expected columns.
	var count int
	err := db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'message'
	`).Scan(&count)
	if err != nil {
		return fmt.Errorf("check whatsapp db: %w", err)
	}
	if count == 0 {
		return errors.New("not a valid WhatsApp database: 'message' table not found")
	}

	// Check for the 'jid' table.
	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'jid'
	`).Scan(&count)
	if err != nil {
		return fmt.Errorf("check whatsapp db: %w", err)
	}
	if count == 0 {
		return errors.New("not a valid WhatsApp database: 'jid' table not found")
	}

	// Check for the 'chat' table.
	err = db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM sqlite_master
		WHERE type = 'table' AND name = 'chat'
	`).Scan(&count)
	if err != nil {
		return fmt.Errorf("check whatsapp db: %w", err)
	}
	if count == 0 {
		return errors.New("not a valid WhatsApp database: 'chat' table not found")
	}

	return nil
}
