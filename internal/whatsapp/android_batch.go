package whatsapp

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"

	"go.kenn.io/msgvault/internal/store"
)

var (
	errLinkReply     = errors.New("link reply")
	errMediaMetadata = errors.New("update attachment metadata")
)

// ErrPartialAndroidImport marks a failed import with committed Android messages.
var ErrPartialAndroidImport = errors.New("partial Android import")

func androidImportError(summary *ImportSummary, err error) error {
	if summary.MessagesAdded > 0 {
		return fmt.Errorf("%w: %w", ErrPartialAndroidImport, err)
	}
	return err
}

type androidMessage struct {
	message           store.Message
	body              sql.NullString
	raw               []byte
	senderAddr, quote string
	media             *waMedia
	attachment        store.AttachmentWrite
	reactions         []store.ReactionRef
	written           bool
}

func (imp *Importer) prepareAndroidAttachment(ctx context.Context, media waMedia, mediaType string, opts ImportOptions) store.AttachmentWrite {
	storagePath, contentHash, storedSize := imp.handleMediaFile(ctx, media, opts)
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

	role := store.AttachmentRoleStandalone
	roleSource := store.AttachmentRoleSourceImporterSemantics
	if mediaType == "sticker" {
		role = store.AttachmentRoleSticker
		roleSource = store.AttachmentRoleSourceProviderExplicit
	}
	return store.AttachmentWrite{
		Filename: filename, MIMEType: mimeType, StoragePath: storagePath,
		ContentHash: contentHash, Size: size, MediaType: mediaType,
		Role: role, RoleSource: roleSource, SourcePartKey: "whatsapp:media",
	}
}

func (imp *Importer) writeAndroidPage(ctx context.Context, sourceID, selfID int64, items []androidMessage) ([]error, error) {
	var failures []error
	if len(items) == 0 {
		return nil, ctx.Err()
	}
	err := imp.store.WithSourceWriteTxContext(ctx, sourceID, func(ctx context.Context) error {
		// Groups without a roster need membership even if a later page fails.
		members := map[int64]struct{}{selfID: {}}
		for i := range items {
			item := &items[i]
			var id int64
			itemErr, txErr := imp.store.WithSourceWriteSavepoint(ctx, func() error {
				var err error
				id, err = imp.writeAndroidMessage(ctx, item)
				return err
			})
			if txErr != nil {
				return txErr
			}
			if itemErr != nil {
				failures = append(failures, fmt.Errorf("message %s: %w", item.message.SourceMessageID, itemErr))
				continue
			}
			item.written = true
			if item.message.SenderID.Valid {
				members[item.message.SenderID.Int64] = struct{}{}
			}
			// Search is rebuildable. Isolate its errors so even a PostgreSQL
			// statement failure leaves the canonical message intact.
			if item.body.Valid {
				indexErr, txErr := imp.store.WithSourceWriteSavepoint(ctx, func() error {
					return imp.store.UpsertFTSContext(ctx, id, "", item.body.String, item.senderAddr, "", "")
				})
				if txErr != nil {
					return txErr
				}
				if indexErr != nil {
					failures = append(failures, fmt.Errorf("upsert FTS: %w", indexErr))
				}
			}
		}
		for pid := range members {
			if err := imp.store.EnsureConversationParticipantContext(ctx, items[0].message.ConversationID, pid, "member"); err != nil {
				return fmt.Errorf("ensure conversation participant: %w", err)
			}
		}
		return ctx.Err()
	})
	return failures, err
}

func (imp *Importer) writeAndroidMessage(ctx context.Context, item *androidMessage) (int64, error) {
	messageID, err := imp.store.UpsertMessageContext(ctx, &item.message)
	if err != nil {
		return 0, fmt.Errorf("upsert message: %w", err)
	}
	if item.body.Valid {
		if err := imp.store.UpsertMessageBodyContext(ctx, messageID, item.body, sql.NullString{}); err != nil {
			return 0, fmt.Errorf("upsert body: %w", err)
		}
	}
	if err := imp.store.UpsertMessageRawWithFormatContext(ctx, messageID, item.raw, "whatsapp_json"); err != nil {
		return 0, fmt.Errorf("upsert raw: %w", err)
	}
	if item.media != nil {
		media := *item.media
		contentHash, mediaType := item.attachment.ContentHash, item.attachment.MediaType
		if item.attachment.StoragePath != "" || contentHash != "" {
			if err := imp.store.UpsertAttachmentRecord(ctx, messageID, item.attachment); err != nil {
				return 0, fmt.Errorf("upsert attachment: %w", err)
			}
		} else {
			// Count actual rows, including media stored by an earlier import.
			if err := imp.store.RecomputeMessageAttachmentStatsContext(ctx, messageID); err != nil {
				return 0, err
			}
		}
		if mediaType != "" || (media.Width.Valid && media.Width.Int64 > 0) {
			if err := imp.updateAttachmentMetadata(ctx, messageID, contentHash, mediaType, media); err != nil {
				return 0, fmt.Errorf("%w: %w", errMediaMetadata, err)
			}
		}
	}

	if item.quote != "" {
		// Read earlier rows in this transaction and prior imports alike.
		parents, err := imp.store.MessageExistsBatchContext(ctx, item.message.SourceID, []string{item.quote})
		if err != nil {
			return 0, fmt.Errorf("lookup reply: %w", err)
		}
		if parent, ok := parents[item.quote]; ok {
			if err := imp.store.SetMessageReplyContext(ctx, messageID, parent); err != nil {
				return 0, fmt.Errorf("%w: %w", errLinkReply, err)
			}
		}
	}
	for _, r := range item.reactions {
		if err := imp.store.UpsertReaction(ctx, messageID, r.ParticipantID, r.Type, r.Value, r.CreatedAt); err != nil {
			return 0, fmt.Errorf("upsert reaction: %w", err)
		}
	}
	return messageID, nil
}
