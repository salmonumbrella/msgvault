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
			imp.refreshStats(ctx, source.ID)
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

	revocations, revokeCounts, err := fetchAndroidRevocations(ctx, waDB)
	if err != nil {
		syncErr = err
		return nil, fmt.Errorf("fetch Android revocations: %w", err)
	}

	batchSize := opts.BatchSize
	if batchSize <= 0 {
		batchSize = 1000
	}

	// Track key_id → message_id for reply threading within each chat.
	// Scoped per chat to bound memory; cross-chat quotes won't thread
	// but that's rare and the quoted text is still in the message body.
	keyIDToMsgID := make(map[string]int64)

	totalLimit := opts.Limit
	totalAdded := int64(0)

	for _, chat := range chats {
		// Clear reply map per chat to prevent unbounded growth.
		clear(keyIDToMsgID)
		if ctx.Err() != nil {
			syncErr = ctx.Err()
			return nil, ctx.Err()
		}

		// Check global limit.
		if totalLimit > 0 && totalAdded >= int64(totalLimit) {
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
				left := int64(totalLimit) - totalAdded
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
			keys := make([]string, 0, len(messages))
			for i, m := range messages {
				msgRowIDs[i] = m.RowID
				keys = append(keys, m.KeyID)
				if revoke, ok := revocations[m.RowID]; ok {
					keys = append(keys, revoke.target)
				}
			}
			// Only the archived identity and deletion state are needed here.
			stored, err := imp.store.StoredMessagesContext(ctx, source.ID, "", keys)
			if err != nil {
				syncErr = err
				return nil, fmt.Errorf("load stored Android messages: %w", err)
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

			for _, waMsg := range messages {
				summary.MessagesProcessed++
				afterID = waMsg.RowID

				existing := stored[waMsg.KeyID]
				if revoke, ok := revocations[waMsg.RowID]; ok {
					wrote, err := imp.revokeAndroid(ctx, summary, source.ID, conversationID, waMsg, revoke, stored[revoke.target])
					if err != nil {
						syncErr = err
						return nil, err
					}
					if wrote {
						chatAdded++
						totalAdded++
					}
					continue
				}
				if revokeCounts[waMsg.KeyID] > 0 {
					summary.MessagesSkipped++
					continue
				}
				if isSkippedType(waMsg.MessageType) || waMsg.KeyID == "" {
					summary.MessagesSkipped++
					continue
				}
				restoring := existing.DeletedFromSourceAt.Valid
				if restoring && (existing.ConversationID != conversationID ||
					(!isMediaType(waMsg.MessageType) && strings.TrimSpace(waMsg.TextData.String) == "")) {
					summary.MessagesSkipped++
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
						pid, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
						if err != nil {
							summary.Errors++
							imp.progress.OnError(fmt.Errorf("ensure sender participant %s: %w", phone, err))
						} else {
							senderID = sql.NullInt64{Int64: pid, Valid: true}
						}
					}
				} else if waMsg.SenderUser.Valid && waMsg.SenderUser.String != "" {
					phone := NormalizePhone(waMsg.SenderUser.String, waMsg.SenderServer.String)
					if phone != "" {
						pid, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
						if err != nil {
							summary.Errors++
							imp.progress.OnError(fmt.Errorf("ensure sender participant %s: %w", phone, err))
						} else {
							senderID = sql.NullInt64{Int64: pid, Valid: true}
						}
					}
				} else if !isGroupChat(chat) && waMsg.FromMe == 0 {
					// In a direct chat, the other person is the sender.
					phone := NormalizePhone(chat.User, chat.Server)
					if phone != "" {
						pid, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
						if err == nil {
							senderID = sql.NullInt64{Int64: pid, Valid: true}
						}
					}
				}

				// Track sender for participant fallback.
				if senderID.Valid {
					chatSenderIDs[senderID.Int64] = struct{}{}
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
				msg := mapMessage(waMsg, conversationID, source.ID, senderID)
				rawJSON, err := json.Marshal(waMsg, json.Deterministic(true))
				if err != nil {
					syncErr = err
					return nil, fmt.Errorf("encode Android message: %w", err)
				}
				var fts *store.FTSDoc
				if bodyText.Valid {
					senderAddr := ""
					if waMsg.FromMe == 1 {
						senderAddr = opts.Phone
					} else if waMsg.SenderServer.Valid && waMsg.SenderServer.String == "lid" {
						senderAddr = resolveLidSender(waMsg.SenderJIDRowID, waMsg.SenderServer.String, lidMap)
					} else if waMsg.SenderUser.Valid {
						senderAddr = NormalizePhone(waMsg.SenderUser.String, waMsg.SenderServer.String)
					}
					fts = &store.FTSDoc{Body: bodyText.String, FromAddr: senderAddr}
				}

				var messageID int64
				if restoring {
					// A failed live write must not expose part of the revoked text.
					msg.PreserveAttachmentStats = existing.HasAttachments
					var clearErr error
					err = imp.store.WithSourceWriteTxContext(ctx, source.ID, func(txCtx context.Context) error {
						messageID, err = imp.store.PersistMessageContext(txCtx, &store.MessagePersistData{
							Message: &msg, BodyText: bodyText, RawMIME: rawJSON, RawFormat: "whatsapp_json",
							PreserveLabels: true, FTS: fts,
						})
						if err != nil {
							return err
						}
						clearErr = imp.store.ClearMessageDeletedFromSourceContext(txCtx, source.ID, waMsg.KeyID)
						return clearErr
					})
					if clearErr != nil {
						syncErr = err
						return nil, fmt.Errorf("restore Android message: %w", err)
					}
				} else {
					messageID, err = imp.store.UpsertMessageContext(ctx, &msg)
				}
				if err != nil {
					summary.Errors++
					imp.progress.OnError(fmt.Errorf("upsert message %s: %w", waMsg.KeyID, err))
					continue
				}
				if !restoring {
					if bodyText.Valid {
						_ = imp.store.UpsertMessageBodyContext(ctx, messageID, bodyText, sql.NullString{})
					}
					_ = imp.store.UpsertMessageRawWithFormatContext(ctx, messageID, rawJSON, "whatsapp_json")
				}

				keyIDToMsgID[waMsg.KeyID] = messageID
				summary.MessagesAdded++
				chatAdded++
				totalAdded++

				// Handle media/attachments.
				if media, ok := mediaMap[waMsg.RowID]; ok {
					summary.AttachmentsFound++
					mediaType := mapMediaType(waMsg.MessageType)

					storagePath, contentHash, storedSize := imp.handleMediaFile(ctx, media, opts)
					if storagePath != "" {
						summary.MediaCopied++
					}

					mimeType := ""
					if media.MimeType.Valid {
						mimeType = media.MimeType.String
					}

					filename := ""
					if media.FilePath.Valid {
						filename = filepath.Base(media.FilePath.String)
					}

					size := int64(0)
					if storagePath != "" {
						size = storedSize
					} else if media.FileSize.Valid {
						size = media.FileSize.Int64
					}

					// Only insert attachment row when we have actual content.
					// Without --media-dir, storagePath and contentHash are both
					// empty; inserting would create broken records.
					if storagePath != "" || contentHash != "" {
						role := store.AttachmentRoleStandalone
						roleSource := store.AttachmentRoleSourceImporterSemantics
						if mediaType == "sticker" {
							role = store.AttachmentRoleSticker
							roleSource = store.AttachmentRoleSourceProviderExplicit
						}
						err := imp.store.UpsertAttachmentRecord(ctx, messageID, store.AttachmentWrite{
							Filename: filename, MIMEType: mimeType, StoragePath: storagePath,
							ContentHash: contentHash, Size: size, MediaType: mediaType,
							Role: role, RoleSource: roleSource, SourcePartKey: "whatsapp:media",
						})
						if err != nil {
							summary.Errors++
							imp.progress.OnError(fmt.Errorf("upsert attachment for message %s: %w", waMsg.KeyID, err))
						}
					} else {
						// No media stored — clear attachment flags set by mapMessage
						// so Parquet/TUI queries don't show phantom attachments.
						// Only clear if the message has no pre-existing attachment rows
						// (a previous import with --media-dir may have created them).
						var existingCount int
						_ = imp.store.DB().QueryRowContext(
							ctx,
							imp.store.Rebind("SELECT COUNT(*) FROM attachments WHERE message_id = ?"),
							messageID,
						).Scan(&existingCount)
						if existingCount == 0 {
							_ = imp.store.RecomputeMessageAttachmentStatsContext(ctx, messageID)
						}
					}

					// Store media metadata in the attachments table is done above.
					// For extra metadata (width, height, duration, media_type),
					// update via a direct SQL call for provider dimensions and duration.
					if mediaType != "" || (media.Width.Valid && media.Width.Int64 > 0) {
						if err := imp.updateAttachmentMetadata(ctx, messageID, contentHash, mediaType, media); err != nil {
							syncErr = err
							return nil, fmt.Errorf("update attachment metadata: %w", err)
						}
					}
				}

				// Handle quoted/reply messages.
				if quoted, ok := quotedMap[waMsg.RowID]; ok {
					if replyToMsgID, found := keyIDToMsgID[quoted.QuotedKeyID]; found {
						if err := imp.setReplyTo(ctx, messageID, replyToMsgID); err != nil {
							syncErr = err
							return nil, fmt.Errorf("link reply: %w", err)
						}
					} else if dbMsgID, lookupErr := imp.lookupMessageByKeyID(ctx, source.ID, quoted.QuotedKeyID); lookupErr == nil && dbMsgID > 0 {
						// Found in DB from a previous import run or another chat.
						if err := imp.setReplyTo(ctx, messageID, dbMsgID); err != nil {
							syncErr = err
							return nil, fmt.Errorf("link reply: %w", err)
						}
					}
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
							pid, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
							if err != nil {
								summary.Errors++
								continue
							}
							reactorID = pid
						} else if r.SenderUser.Valid && r.SenderUser.String != "" {
							phone := NormalizePhone(r.SenderUser.String, r.SenderServer.String)
							if phone == "" {
								continue // Non-phone JID — skip reaction.
							}
							pid, err := imp.store.EnsureParticipantByPhone(ctx, phone, "", "whatsapp")
							if err != nil {
								summary.Errors++
								continue
							}
							reactorID = pid
						} else {
							// Self reaction.
							reactorID = selfParticipantID
						}

						createdAt := time.Unix(r.Timestamp/1000, 0).UTC()
						if err := imp.store.UpsertReaction(ctx, messageID, reactorID, reactionTypeEmoji, reactionValue, createdAt); err != nil {
							summary.Errors++
							imp.progress.OnError(fmt.Errorf("upsert reaction: %w", err))
						} else {
							summary.ReactionsAdded++
						}
					}
				}

				// Restores already wrote the search document with the body.
				if !restoring && fts != nil {
					if err := imp.store.UpsertFTSContext(ctx, messageID, "", fts.Body, fts.FromAddr, "", ""); err != nil {
						summary.Errors++
						imp.progress.OnError(fmt.Errorf("upsert FTS: %w", err))
					}
				}
			}

			// Update sync run progress counters (for monitoring, not resume).
			// Resume is not implemented yet — re-running is safe due to upsert dedup.
			_ = imp.store.UpdateSyncCheckpoint(syncID, &store.Checkpoint{
				MessagesProcessed: summary.MessagesProcessed,
				MessagesAdded:     summary.MessagesAdded,
				MessagesUpdated:   summary.MessagesUpdated,
			})

			imp.progress.OnProgress(summary.MessagesProcessed, summary.MessagesAdded, summary.MessagesSkipped)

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
	imp.refreshStats(ctx, source.ID)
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

// refreshStats recomputes the source's conversation counts. It ignores
// cancellation because the messages it counts are already committed.
func (imp *Importer) refreshStats(ctx context.Context, sourceID int64) {
	if err := imp.store.RecomputeConversationStatsContext(context.WithoutCancel(ctx), sourceID); err != nil {
		imp.progress.OnError(fmt.Errorf("recompute conversation stats: %w", err))
	}
}

// skipRevoke counts a revoke that changed nothing. A reason is reported
// without message IDs; an empty reason is a quiet repeat of an applied revoke.
func (imp *Importer) skipRevoke(summary *ImportSummary, reason string) {
	summary.MessagesSkipped++
	if reason != "" {
		summary.Errors++
		imp.progress.OnError(errors.New("skipping WhatsApp revoke: " + reason))
	}
}

// revokeAndroid applies one message_revoked row. Competing rows for its target
// make it ambiguous, so nothing is written.
func (imp *Importer) revokeAndroid(
	ctx context.Context, summary *ImportSummary, sourceID, conversationID int64,
	waMsg waMessage, revoke androidRevocation, existing store.StoredMessage,
) (bool, error) {
	if revoke.count > 1 {
		imp.skipRevoke(summary, "competing messages make its target ambiguous")
		return false, nil
	}
	sentAt := mapMessage(waMsg, conversationID, sourceID, sql.NullInt64{}).SentAt
	_, wrote, err := imp.revokeMessage(ctx, summary, sourceID, conversationID, revoke.target, existing, sentAt)
	return wrote, err
}

// revokeMessage applies an explicit, unambiguous revoke in its own chat. An
// archived message loses all derived text together before it is marked,
// keeping raw and media; an unarchived one is stored as a textless marked row.
// It returns the message as stored afterwards and whether it wrote anything.
func (imp *Importer) revokeMessage(
	ctx context.Context, summary *ImportSummary, sourceID, conversationID int64,
	key string, existing store.StoredMessage, sentAt sql.NullTime,
) (store.StoredMessage, bool, error) {
	if existing.ID == 0 {
		return imp.storeRevoked(ctx, summary, sourceID, conversationID, key, sentAt)
	}
	if existing.ConversationID != conversationID {
		imp.skipRevoke(summary, "its target is archived in another conversation")
		return existing, false, nil
	}
	// A previous live write may have committed before clearing its mark.
	if existing.DeletedFromSourceAt.Valid && !existing.Snippet.Valid {
		empty, err := imp.store.MessageContentMatchesContext(ctx, existing.ID, sql.NullString{}, store.FTSDoc{})
		if err != nil || empty {
			imp.skipRevoke(summary, "")
			return existing, false, err
		}
	}
	err := imp.store.WithSourceWriteTxContext(ctx, sourceID, func(txCtx context.Context) error {
		if err := imp.store.UpdateMessageDerivedText(txCtx, existing.ID,
			sql.NullString{}, sql.NullString{}, sql.NullString{}, store.FTSDoc{}); err != nil {
			return fmt.Errorf("clear revoked WhatsApp message: %w", err)
		}
		if err := imp.store.MarkMessageDeletedContext(txCtx, sourceID, key); err != nil {
			return fmt.Errorf("mark revoked WhatsApp message: %w", err)
		}
		return nil
	})
	if err != nil {
		return existing, false, err
	}
	summary.MessagesUpdated++
	existing.DeletedFromSourceAt, existing.Snippet = sql.NullTime{Valid: true}, sql.NullString{}
	return existing, true, nil
}

// storeRevoked keeps a revoke whose message was never archived: a row under the
// true target key with the deletion mark and no body, raw payload, or search
// text, so nothing from the revoke row leaks. A later live row restores it in
// place. One transaction means a failure leaves neither the row nor the mark.
func (imp *Importer) storeRevoked(
	ctx context.Context, summary *ImportSummary, sourceID, conversationID int64,
	key string, sentAt sql.NullTime,
) (store.StoredMessage, bool, error) {
	msg := store.Message{
		ConversationID: conversationID, SourceID: sourceID, SourceMessageID: key,
		MessageType: "whatsapp", SentAt: sentAt, ArchivedAt: time.Now(),
	}
	var messageID int64
	err := imp.store.WithSourceWriteTxContext(ctx, sourceID, func(txCtx context.Context) error {
		var err error
		messageID, err = imp.store.PersistMessageContext(txCtx, &store.MessagePersistData{
			Message: &msg, PreserveLabels: true, FTS: &store.FTSDoc{},
		})
		if err != nil {
			return fmt.Errorf("store revoked WhatsApp message: %w", err)
		}
		if err := imp.store.MarkMessageDeletedContext(txCtx, sourceID, key); err != nil {
			return fmt.Errorf("mark revoked WhatsApp message: %w", err)
		}
		return nil
	})
	if err != nil {
		return store.StoredMessage{}, false, err
	}
	summary.MessagesAdded++
	return store.StoredMessage{
		ID: messageID, ConversationID: conversationID, DeletedFromSourceAt: sql.NullTime{Valid: true},
	}, true, nil
}

// lookupMessageByKeyID looks up a previously imported message by its WhatsApp key_id.
// Returns 0 if not found.
func (imp *Importer) lookupMessageByKeyID(ctx context.Context, sourceID int64, keyID string) (int64, error) {
	var msgID int64
	err := imp.store.DB().QueryRowContext(
		ctx,
		imp.store.Rebind(`SELECT id FROM messages WHERE source_id = ? AND source_message_id = ?`),
		sourceID, keyID,
	).Scan(&msgID)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	return msgID, err
}

// setReplyTo sets the reply_to_message_id on a message.
func (imp *Importer) setReplyTo(ctx context.Context, messageID, replyToID int64) error {
	return imp.store.SetMessageReplyContext(ctx, messageID, replyToID)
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
