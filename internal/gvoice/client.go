package gvoice

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/attachmentpolicy"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textimport"
)

const defaultPageSize = 500

// Client reads from a Google Voice Takeout export and imports messages
// into the msgvault store.
type Client struct {
	takeoutDir     string
	owner          ownerPhones
	identifier     string // GV phone number used as source identifier
	afterDate      time.Time
	beforeDate     time.Time
	limit          int
	index          []indexEntry
	indexBuilt     bool
	logger         *slog.Logger
	pageSize       int
	attachmentsDir string
}

// ClientOption configures a Client.
type ClientOption func(*Client)

// WithAfterDate filters to messages on or after this date.
func WithAfterDate(t time.Time) ClientOption {
	return func(c *Client) { c.afterDate = t }
}

// WithBeforeDate filters to messages before this date.
func WithBeforeDate(t time.Time) ClientOption {
	return func(c *Client) { c.beforeDate = t }
}

// WithLimit sets the maximum number of messages to import.
func WithLimit(n int) ClientOption {
	return func(c *Client) { c.limit = n }
}

// WithLogger sets the logger for the client.
func WithLogger(l *slog.Logger) ClientOption {
	return func(c *Client) { c.logger = l }
}

// WithAttachmentsDir sets the archive attachment root. When it is empty the
// client stores no voicemail audio and behaves as before.
func WithAttachmentsDir(dir string) ClientOption {
	return func(c *Client) { c.attachmentsDir = dir }
}

// NewClient creates a Client from a Google Voice Takeout directory.
// The directory should be the "Voice" folder containing "Calls/"
// and "Phones.vcf".
func NewClient(
	takeoutDir string, opts ...ClientOption,
) (*Client, error) {
	info, err := os.Stat(takeoutDir)
	if err != nil {
		return nil, fmt.Errorf("takeout directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("not a directory: %s", takeoutDir)
	}

	callsDir := filepath.Join(takeoutDir, "Calls")
	if _, err := os.Stat(callsDir); err != nil {
		return nil, fmt.Errorf(
			"calls directory not found in %s: %w",
			takeoutDir, err,
		)
	}

	vcfPath := filepath.Join(takeoutDir, "Phones.vcf")
	vcfData, err := os.ReadFile(vcfPath)
	if err != nil {
		return nil, fmt.Errorf("read Phones.vcf: %w", err)
	}

	owner, err := parseVCF(vcfData)
	if err != nil {
		return nil, fmt.Errorf("parse Phones.vcf: %w", err)
	}

	c := &Client{
		takeoutDir: takeoutDir,
		owner:      owner,
		identifier: owner.GoogleVoice,
		logger:     slog.Default(),
		pageSize:   defaultPageSize,
	}

	for _, opt := range opts {
		opt(c)
	}

	return c, nil
}

// Identifier returns the Google Voice phone number.
func (c *Client) Identifier() string {
	return c.identifier
}

// Close is a no-op for the Takeout client.
func (c *Client) Close() error {
	return nil
}

// Import reads all matching messages from the Takeout export and
// writes them into the msgvault store.
func (c *Client) Import(
	ctx context.Context,
	s *store.Store,
	sourceID int64,
) (*ImportSummary, error) {
	if err := c.buildIndex(); err != nil {
		return nil, fmt.Errorf("build index: %w", err)
	}

	summary := &ImportSummary{}

	var maxMessageID int64
	if err := s.DB().QueryRowContext(ctx, `SELECT COALESCE(MAX(id), 0) FROM messages`).Scan(&maxMessageID); err != nil {
		return nil, fmt.Errorf("read message boundary: %w", err)
	}

	// Ensure labels
	labelIDs, err := c.ensureLabels(ctx, s, sourceID)
	if err != nil {
		return nil, err
	}

	// Caches
	phoneCache := map[string]int64{} // phone → participantID
	nameEvidenceCache := map[string]struct{}{}
	convCache := map[string]int64{} // threadID → conversationID
	files := make(map[string]*textFile)

	// Resolve owner participant once for all messages
	ownerID, err := c.resolveParticipant(
		ctx, s, sourceID, c.owner.GoogleVoice, "", false,
		phoneCache, nameEvidenceCache, summary,
	)
	if err != nil {
		return nil, fmt.Errorf("resolve owner: %w", err)
	}

	// Earlier batches remain committed even if a later batch rolls back.
	finish := func(importErr error) (*ImportSummary, error) {
		if summary.MessagesImported > 0 || importErr == nil {
			// Refresh committed work even after cancellation.
			if err := s.RecomputeConversationStatsContext(context.WithoutCancel(ctx), sourceID); err != nil {
				importErr = errors.Join(importErr, fmt.Errorf("recompute stats: %w", err))
			}
		}
		return summary, importErr
	}

	for i := 0; i < len(c.index); {
		entry := c.index[i]
		if err := ctx.Err(); err != nil {
			return finish(err)
		}
		if c.limit > 0 && summary.MessagesImported >= c.limit {
			break
		}

		switch entry.FileType {
		case fileTypeText, fileTypeGroup:
			const batchSize = 50
			size := min(batchSize, len(c.index)-i)
			if c.limit > 0 {
				size = min(size, c.limit-summary.MessagesImported)
			}
			var batch []*preparedText
			// Keep ten interleaved threads together, but avoid pinning a
			// whole export per entry. Like mbox and PST, stop adding files
			// at 32 MiB of input. A single large thread can exceed it.
			const maxFiles = 10
			const batchBytes = 32 << 20
			var retained int
			if file := files[entry.FilePath]; file != nil {
				retained = len(file.raw)
			}
			end := i + size
			for ; i < end; i++ {
				e := &c.index[i]
				if e.FileType != fileTypeText && e.FileType != fileTypeGroup {
					break
				}
				if err := ctx.Err(); err != nil {
					return finish(err)
				}
				cached := files[e.FilePath] != nil
				if !cached && (len(files) >= maxFiles || retained >= batchBytes) {
					break
				}
				text, err := c.prepareTextEntry(ctx, s, sourceID, e, ownerID, files,
					phoneCache, nameEvidenceCache, convCache, summary)
				if file := files[e.FilePath]; !cached && file != nil {
					retained += len(file.raw)
				}
				if err != nil {
					c.logger.Warn("failed to prepare text entry", "id", e.ID, "error", err)
					summary.Skipped++
					continue
				}
				batch = append(batch, text)
			}
			// Keep only the parsed thread continuing into the next batch.
			last := c.index[i-1].FilePath
			file := files[last]
			clear(files)
			if file != nil && i < len(c.index) && c.index[i].FilePath == last {
				files[last] = file
			}
			if len(batch) == 0 {
				continue
			}
			written, err := c.writeTextBatch(ctx, s, sourceID, batch, labelIDs)
			if err != nil {
				return finish(fmt.Errorf("write text batch: %w", err))
			}
			summary.MessagesImported += written
			summary.Skipped += len(batch) - written

		default:
			i++
			if err := c.importCallEntry(
				ctx, s, sourceID, &entry, ownerID,
				labelIDs, phoneCache, nameEvidenceCache, convCache, summary,
				maxMessageID,
			); err != nil {
				c.logger.Warn(
					"failed to import call entry",
					"id", entry.ID,
					"error", err,
				)
				summary.Skipped++
				continue
			}
		}
	}

	return finish(ctx.Err())
}

func (c *Client) ensureLabels(
	ctx context.Context,
	s *store.Store, sourceID int64,
) (map[string]int64, error) {
	labels := map[string]int64{}
	for _, name := range []string{
		"sms", "mms", "call_received",
		"call_placed", "call_missed", "voicemail",
	} {
		id, err := s.EnsureLabel(ctx, sourceID, name, name, "user")
		if err != nil {
			return nil, fmt.Errorf("ensure label %q: %w", name, err)
		}
		labels[name] = id
	}
	return labels, nil
}

type textFile struct {
	raw               []byte
	messages          []textMessage
	groupParticipants []string
}

type preparedText struct {
	labels  []string
	message store.Message
	body    string
	raw     []byte
	members []int64
	from    int64
	to      []int64
}

func (c *Client) prepareTextEntry(
	ctx context.Context,
	s *store.Store,
	sourceID int64,
	entry *indexEntry,
	ownerID int64,
	files map[string]*textFile,
	phoneCache map[string]int64,
	nameEvidenceCache map[string]struct{},
	convCache map[string]int64,
	summary *ImportSummary,
) (*preparedText, error) {
	file := files[entry.FilePath]
	if file == nil {
		raw, err := os.ReadFile(entry.FilePath)
		if err != nil {
			return nil, err
		}
		messages, group, err := parseTextHTML(bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}
		file = &textFile{raw: raw, messages: messages, groupParticipants: group}
		files[entry.FilePath] = file
	}
	messages := file.messages
	if entry.MessageIndex >= len(messages) {
		return nil, fmt.Errorf(
			"message index %d out of range (file has %d messages)",
			entry.MessageIndex, len(messages),
		)
	}

	msg := messages[entry.MessageIndex]

	// Resolve conversation
	convType := "direct_chat"
	title := ""
	if entry.FileType == fileTypeGroup {
		convType = "group_chat"
		title = "Group"
	}

	convID, err := c.ensureConv(
		ctx,
		s, sourceID, entry.ThreadID, convType, title,
		convCache, summary,
	)
	if err != nil {
		return nil, fmt.Errorf("ensure conversation: %w", err)
	}

	// Resolve sender
	senderID, err := c.resolveParticipant(
		ctx, s, sourceID, msg.SenderPhone, msg.SenderName, !msg.IsMe,
		phoneCache, nameEvidenceCache, summary,
	)
	if err != nil {
		return nil, fmt.Errorf("resolve sender: %w", err)
	}

	// For direct chats, resolve the other party (the non-Me participant).
	// For outbound messages msg.SenderPhone is the owner's number, so
	// senderID == ownerID and cannot be used as the "to" recipient.
	contactID := senderID
	if entry.FileType == fileTypeText && msg.IsMe {
		contactID, err = c.resolveContactID(
			ctx, s, sourceID, messages, phoneCache, nameEvidenceCache, summary,
		)
		if err != nil {
			return nil, fmt.Errorf("resolve contact: %w", err)
		}
	}

	text := &preparedText{body: msg.Body, from: senderID, raw: file.raw, labels: entry.Labels}
	text.members = []int64{senderID, ownerID}
	if contactID != senderID {
		text.members = append(text.members, contactID)
	}
	var groupIDs []int64
	for _, phone := range file.groupParticipants {
		pid, err := c.resolveParticipant(ctx, s, sourceID, phone, "", false,
			phoneCache, nameEvidenceCache, summary)
		if err != nil {
			return nil, fmt.Errorf("resolve group participant: %w", err)
		}
		if pid > 0 {
			groupIDs = append(groupIDs, pid)
		}
	}
	text.members = append(text.members, groupIDs...)
	if msg.IsMe {
		text.from = ownerID
		if entry.FileType == fileTypeGroup && len(file.groupParticipants) > 0 {
			text.to = groupIDs
		} else if contactID > 0 {
			text.to = []int64{contactID}
		}
	} else if ownerID > 0 {
		text.to = []int64{ownerID}
	}

	// Build message
	msgType := MessageTypeForFileType(entry.FileType)
	isFromMe := msg.IsMe

	senderIDNull := sql.NullInt64{}
	if senderID > 0 {
		senderIDNull = sql.NullInt64{Int64: senderID, Valid: true}
	}

	sentAt := sql.NullTime{}
	if !msg.Timestamp.IsZero() {
		sentAt = sql.NullTime{Time: msg.Timestamp, Valid: true}
	}

	hasAttachments := len(msg.Attachments) > 0

	text.message = store.Message{
		SourceID:        sourceID,
		SourceMessageID: entry.ID,
		ConversationID:  convID,
		Snippet:         nullStr(snippet(msg.Body)),
		SentAt:          sentAt,
		MessageType:     msgType,
		SenderID:        senderIDNull,
		IsFromMe:        isFromMe,
		HasAttachments:  hasAttachments,
		SizeEstimate:    int64(len(msg.Body)),
	}
	return text, nil
}

func (c *Client) writeTextBatch(ctx context.Context, s *store.Store, sourceID int64,
	batch []*preparedText, labelIDs map[string]int64,
) (int, error) {
	written := 0
	err := s.WithSourceWriteTxContext(ctx, sourceID, func(ctx context.Context) error {
		for _, text := range batch {
			var msgID int64
			msgErr, txErr := s.WithSourceWriteSavepoint(ctx, func() error {
				var err error
				msgID, err = writeText(ctx, s, text, labelIDs)
				return err
			})
			if txErr != nil {
				return txErr
			}
			if msgErr != nil {
				c.logger.Warn("failed to import text entry", "id", text.message.SourceMessageID, "error", msgErr)
				continue
			}
			// Search is best effort. Roll back a failed index write separately
			// so PostgreSQL can continue the transaction with the text intact.
			indexErr, txErr := s.WithSourceWriteSavepoint(ctx, func() error {
				return s.IndexStoredMessageContext(ctx, msgID)
			})
			if txErr != nil {
				return txErr
			}
			if indexErr != nil {
				c.logger.Warn("failed to index message for search", "message_id", msgID, "error", indexErr)
			}
			written++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return written, nil
}

func writeText(ctx context.Context, s *store.Store, text *preparedText, labelIDs map[string]int64) (int64, error) {
	for _, id := range text.members {
		if id > 0 {
			if err := s.EnsureConversationParticipantContext(ctx, text.message.ConversationID, id, "member"); err != nil {
				return 0, fmt.Errorf("ensure conversation participant: %w", err)
			}
		}
	}
	msgID, err := s.UpsertMessageContext(ctx, &text.message)
	if err != nil {
		return 0, fmt.Errorf("upsert message: %w", err)
	}

	// Store body
	if err := s.UpsertMessageBodyContext(
		ctx,
		msgID,
		sql.NullString{String: text.body, Valid: text.body != ""},
		sql.NullString{},
	); err != nil {
		return 0, fmt.Errorf("upsert message body: %w", err)
	}

	if err := s.UpsertMessageRawWithFormatContext(ctx, msgID, text.raw, "gvoice_html"); err != nil {
		return 0, fmt.Errorf("store raw HTML: %w", err)
	}
	if text.from > 0 {
		if err := s.ReplaceMessageRecipientsContext(ctx, msgID, "from", []int64{text.from}, nil); err != nil {
			return 0, fmt.Errorf("write sender: %w", err)
		}
	}
	// Replace even an empty recipient list to clear stale rows on re-import.
	if err := s.ReplaceMessageRecipientsContext(ctx, msgID, "to", text.to, nil); err != nil {
		return 0, fmt.Errorf("write recipients: %w", err)
	}

	var ids []int64
	for _, label := range text.labels {
		ids = append(ids, labelIDs[label])
	}
	if text.message.HasAttachments {
		ids = append(ids, labelIDs["mms"])
	}
	return msgID, s.AddMessageLabels(ctx, msgID, ids)
}

func (c *Client) importCallEntry(
	ctx context.Context,
	s *store.Store,
	sourceID int64,
	entry *indexEntry,
	ownerID int64,
	labelIDs map[string]int64,
	phoneCache map[string]int64,
	nameEvidenceCache map[string]struct{},
	convCache map[string]int64,
	summary *ImportSummary,
	maxMessageID int64,
) error {
	f, err := os.Open(entry.FilePath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()

	record, err := parseCallHTML(f)
	if err != nil {
		return err
	}

	// Resolve conversation
	convID, err := c.ensureConv(
		ctx,
		s, sourceID, entry.ThreadID, "direct_chat", "",
		convCache, summary,
	)
	if err != nil {
		return fmt.Errorf("ensure conversation: %w", err)
	}

	// Resolve contact
	contactID, err := c.resolveParticipant(
		ctx, s, sourceID, record.Phone, record.Name, true,
		phoneCache, nameEvidenceCache, summary,
	)
	if err != nil {
		return fmt.Errorf("resolve contact: %w", err)
	}
	if contactID > 0 {
		_ = s.EnsureConversationParticipantContext(
			ctx,
			convID, contactID, "member",
		)
	}

	// Ensure owner as conversation participant
	if ownerID > 0 {
		_ = s.EnsureConversationParticipantContext(
			ctx,
			convID, ownerID, "member",
		)
	}

	// Determine sender
	var senderID int64
	isFromMe := false
	switch record.CallType {
	case fileTypePlaced:
		senderID = ownerID
		isFromMe = true
	default:
		senderID = contactID
	}

	// Build body
	var body strings.Builder
	switch record.CallType {
	case fileTypeReceived:
		fmt.Fprintf(&body, "Received call from %s", record.Name)
	case fileTypePlaced:
		fmt.Fprintf(&body, "Placed call to %s", record.Name)
	case fileTypeMissed:
		fmt.Fprintf(&body, "Missed call from %s", record.Name)
	case fileTypeVoicemail:
		fmt.Fprintf(&body, "Voicemail from %s", record.Name)
	default:
		// fileTypeText / fileTypeGroup are not call records; leave body empty.
	}
	if record.Duration != "" {
		fmt.Fprintf(&body, " (%s)", formatDuration(record.Duration))
	}

	msgType := MessageTypeForFileType(entry.FileType)

	senderIDNull := sql.NullInt64{}
	if senderID > 0 {
		senderIDNull = sql.NullInt64{
			Int64: senderID, Valid: true,
		}
	}

	sentAt := sql.NullTime{}
	if !record.Timestamp.IsZero() {
		sentAt = sql.NullTime{
			Time: record.Timestamp, Valid: true,
		}
	}

	bodyStr := body.String()
	msgID, err := s.UpsertMessageContext(ctx, &store.Message{
		SourceID:                sourceID,
		SourceMessageID:         entry.ID,
		ConversationID:          convID,
		Snippet:                 nullStr(snippet(bodyStr)),
		SentAt:                  sentAt,
		MessageType:             msgType,
		SenderID:                senderIDNull,
		IsFromMe:                isFromMe,
		SizeEstimate:            int64(len(bodyStr)),
		PreserveAttachmentStats: true,
	})
	if err != nil {
		return fmt.Errorf("upsert message: %w", err)
	}

	// Received and placed calls connected; a voicemail's duration is the
	// recording, and a missed call never connected.
	connected := 0
	if record.CallType == fileTypeReceived || record.CallType == fileTypePlaced {
		connected = durationSeconds(record.Duration)
	}
	if err := s.SetMessageMetadataContext(ctx, msgID, store.CallConnectedMetadata(connected)); err != nil {
		return fmt.Errorf("record call length: %w", err)
	}

	// Store body
	if err := s.UpsertMessageBodyContext(
		ctx,
		msgID,
		sql.NullString{String: bodyStr, Valid: bodyStr != ""},
		sql.NullString{},
	); err != nil {
		return fmt.Errorf("upsert message body: %w", err)
	}

	// Store raw HTML
	rawData, rErr := os.ReadFile(entry.FilePath)
	if rErr == nil {
		_ = s.UpsertMessageRawWithFormatContext(
			ctx,
			msgID, rawData, "gvoice_html",
		)
	}

	// Write message_recipients
	if err := writeCallRecipients(
		ctx,
		s, msgID, ownerID, contactID, record.CallType,
	); err != nil {
		return fmt.Errorf("write message recipients: %w", err)
	}
	if err := s.IndexStoredMessageContext(ctx, msgID); err != nil {
		c.logger.Warn("failed to index message for search", "message_id", msgID, "error", err)
	}

	// Link labels
	for _, labelName := range entry.Labels {
		if lid, ok := labelIDs[labelName]; ok {
			_ = s.LinkMessageLabel(ctx, msgID, lid)
		}
	}

	// New messages' attachments are included in the incremental cache export.
	if err := c.storeVoicemailAudio(ctx, s, msgID, entry, record, msgID <= maxMessageID); err != nil {
		c.logger.Warn(
			"failed to associate voicemail audio",
			"id", entry.ID,
			"error", err,
		)
	}

	summary.MessagesImported++
	return nil
}

// storeVoicemailAudio associates the recording named by one voicemail HTML
// record with its message, or records a typed acquisition gap.
func (c *Client) storeVoicemailAudio(
	ctx context.Context,
	s *store.Store,
	msgID int64,
	entry *indexEntry,
	record *callRecord,
	invalidateCache bool,
) error {
	if entry.FileType != fileTypeVoicemail {
		return nil
	}
	if c.attachmentsDir == "" {
		return nil
	}

	name := record.AudioSrc
	var previous store.AttachmentWrite
	err := s.DB().QueryRowContext(ctx, s.Rebind(`
		SELECT COALESCE(filename, ''), COALESCE(mime_type, ''), COALESCE(storage_path, ''),
		       COALESCE(content_hash, ''), COALESCE(size, 0),
		       COALESCE(source_attachment_id, ''), COALESCE(media_type, ''),
		       COALESCE(width, 0), COALESCE(height, 0), COALESCE(duration_ms, 0),
		       COALESCE(CAST(attachment_metadata AS TEXT), ''),
		       COALESCE(attachment_role, ''), COALESCE(role_source, ''),
		       COALESCE(source_part_key, ''), COALESCE(content_id, ''),
		       COALESCE(attachment_state, ''), COALESCE(attachment_skip_reason, '')
		FROM attachments
		WHERE message_id = ? AND source_part_key = ?
	`), msgID, voicemailAudioPartKey).Scan(
		&previous.Filename, &previous.MIMEType, &previous.StoragePath, &previous.ContentHash, &previous.Size,
		&previous.SourceAttachmentID, &previous.MediaType, &previous.Width, &previous.Height, &previous.DurationMS,
		&previous.Metadata, &previous.Role, &previous.RoleSource, &previous.SourcePartKey, &previous.ContentID,
		&previous.State, &previous.SkipReason,
	)
	if err != nil && err != sql.ErrNoRows {
		return fmt.Errorf("check existing voicemail audio: %w", err)
	}
	existing := err == nil

	write := store.AttachmentWrite{
		Filename:      name,
		MediaType:     "audio",
		Role:          store.AttachmentRoleStandalone,
		RoleSource:    store.AttachmentRoleSourceImporterSemantics,
		SourcePartKey: voicemailAudioPartKey,
		State:         attachmentpolicy.StateFailed,
		SkipReason:    attachmentpolicy.SkipFetchFailure,
	}

	if name != "" &&
		!strings.ContainsAny(name, "/\\:\x00") &&
		strings.EqualFold(filepath.Ext(name), ".mp3") {
		write.MIMEType = "audio/mpeg"
		srcPath := filepath.Join(filepath.Dir(entry.FilePath), name)
		relPath, contentHash, size, err := export.StoreAttachmentFromPath(
			ctx,
			c.attachmentsDir, srcPath, 0,
		)
		if err == nil {
			write.StoragePath = relPath
			write.ContentHash = contentHash
			write.Size = size
			write.State = attachmentpolicy.StateStored
			write.SkipReason = ""
		} else {
			write.ContentHash = contentHash
		}
	}

	if write.State == attachmentpolicy.StateFailed && existing &&
		previous.State == attachmentpolicy.StateStored &&
		previous.StoragePath != "" && previous.ContentHash != "" {
		return nil
	}
	if existing && write == previous {
		return nil
	}

	if err := s.UpsertAttachmentRecordWithStats(ctx, msgID, write, invalidateCache); err != nil {
		return fmt.Errorf("write voicemail audio record: %w", err)
	}
	return nil
}

// resolveContactID finds the non-Me participant in a direct chat's message
// list and returns their participant ID. Returns 0 if no non-Me sender is
// found (e.g., a file containing only outbound messages with no replies).
func (c *Client) resolveContactID(
	ctx context.Context,
	s *store.Store,
	sourceID int64,
	messages []textMessage,
	phoneCache map[string]int64,
	nameEvidenceCache map[string]struct{},
	summary *ImportSummary,
) (int64, error) {
	for _, m := range messages {
		if !m.IsMe && m.SenderPhone != "" {
			pid, err := c.resolveParticipant(
				ctx, s, sourceID, m.SenderPhone, m.SenderName, true,
				phoneCache, nameEvidenceCache, summary,
			)
			if err != nil {
				return 0, err
			}
			if pid > 0 {
				return pid, nil
			}
		}
	}
	return 0, nil
}

// writeCallRecipients writes from/to rows for a call record.
// Placed calls: from=owner, to=contact.
// Received/missed/voicemail: from=contact, to=owner.
func writeCallRecipients(
	ctx context.Context,
	s *store.Store,
	msgID, ownerID, contactID int64,
	callType fileType,
) error {
	var fromID, toID int64
	switch callType {
	case fileTypePlaced:
		fromID = ownerID
		toID = contactID
	default:
		fromID = contactID
		toID = ownerID
	}
	if fromID > 0 {
		if err := s.ReplaceMessageRecipientsContext(
			ctx,
			msgID, "from", []int64{fromID}, nil,
		); err != nil {
			return err
		}
	}
	if toID > 0 {
		if err := s.ReplaceMessageRecipientsContext(
			ctx,
			msgID, "to", []int64{toID}, nil,
		); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) ensureConv(
	ctx context.Context,
	s *store.Store,
	sourceID int64,
	threadID, convType, title string,
	cache map[string]int64,
	summary *ImportSummary,
) (int64, error) {
	if id, ok := cache[threadID]; ok {
		return id, nil
	}
	id, err := s.EnsureConversationWithTypeContext(
		ctx,
		sourceID, threadID, convType, title,
	)
	if err != nil {
		return 0, err
	}
	cache[threadID] = id
	summary.ConversationsImported++
	return id, nil
}

func (c *Client) resolveParticipant(
	ctx context.Context,
	s *store.Store,
	sourceID int64,
	phone, displayName string,
	recordNativeName bool,
	cache map[string]int64,
	nameEvidenceCache map[string]struct{},
	summary *ImportSummary,
) (int64, error) {
	if phone == "" {
		return 0, nil
	}
	normalized, err := textimport.NormalizePhone(phone)
	if err != nil {
		return 0, nil //nolint:nilerr // non-normalizable phones are skipped silently
	}
	id, ok := cache[normalized]
	if !ok {
		id, err = s.EnsureParticipantByPhone(
			ctx,
			normalized, displayName, "google_voice",
		)
		if err != nil {
			return 0, err
		}
		cache[normalized] = id
		summary.ParticipantsResolved++
	}
	name := strings.TrimSpace(displayName)
	if recordNativeName && id > 0 && name != "" {
		key := fmt.Sprintf("%d\x00%s", id, name)
		if _, recorded := nameEvidenceCache[key]; !recorded {
			_, err := s.RecordContactObservationContext(ctx, id, store.ParticipantContactObservationInput{
				SourceID: &sourceID, AddressKind: store.ContactAddressDisplayName,
				OriginalValue: name,
				Envelope:      store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation, SourceRef: new("google_voice_takeout")},
			})
			if err != nil {
				return 0, fmt.Errorf("record Google Voice participant name: %w", err)
			}
			nameEvidenceCache[key] = struct{}{}
		}
	}
	return id, nil
}

// buildIndex walks the Calls directory, parses each HTML file, and
// builds a sorted index of all messages and call records.
func (c *Client) buildIndex() error {
	if c.indexBuilt {
		return nil
	}

	callsDir := filepath.Join(c.takeoutDir, "Calls")
	entries, err := os.ReadDir(callsDir)
	if err != nil {
		return fmt.Errorf("read Calls directory: %w", err)
	}

	c.logger.Info("building index", "files", len(entries))

	var index []indexEntry
	skipped := 0

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		_, ft, err := classifyFile(entry.Name())
		if err != nil {
			skipped++
			continue
		}

		filePath := filepath.Join(callsDir, entry.Name())

		switch ft {
		case fileTypeText, fileTypeGroup:
			ents, err := c.indexTextFile(filePath, ft)
			if err != nil {
				c.logger.Warn(
					"failed to index text file",
					"file", entry.Name(),
					"error", err,
				)
				continue
			}
			index = append(index, ents...)

		default:
			ent, err := c.indexCallFile(filePath, ft)
			if err != nil {
				c.logger.Warn(
					"failed to index call file",
					"file", entry.Name(),
					"error", err,
				)
				continue
			}
			index = append(index, *ent)
		}
	}

	// Apply date filters
	var filtered []indexEntry
	for _, e := range index {
		if !c.afterDate.IsZero() && e.Timestamp.Before(c.afterDate) {
			continue
		}
		if !c.beforeDate.IsZero() &&
			!e.Timestamp.Before(c.beforeDate) {
			continue
		}
		filtered = append(filtered, e)
	}

	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].Timestamp.Before(filtered[j].Timestamp)
	})

	c.index = filtered
	c.indexBuilt = true

	c.logger.Info("index built",
		"total_entries", len(index),
		"filtered_entries", len(filtered),
		"skipped_files", skipped,
	)

	return nil
}

func (c *Client) indexTextFile(
	filePath string, ft fileType,
) ([]indexEntry, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	messages, groupParticipants, err := parseTextHTML(f)
	if err != nil {
		return nil, err
	}

	var result []indexEntry
	for i, msg := range messages {
		bodyPrefix := msg.Body
		if len(bodyPrefix) > 50 {
			bodyPrefix = bodyPrefix[:50]
		}
		id := computeMessageID(
			msg.SenderPhone,
			msg.Timestamp.Format(time.RFC3339Nano),
			bodyPrefix,
		)

		var threadID string
		if ft == fileTypeGroup {
			threadID = computeThreadID(
				fileTypeGroup,
				"", groupParticipants,
			)
		} else {
			otherPhone := msg.SenderPhone
			if msg.IsMe {
				for _, m := range messages {
					if !m.IsMe {
						otherPhone = m.SenderPhone
						break
					}
				}
			}
			threadID = computeThreadID(
				fileTypeText,
				otherPhone, nil,
			)
		}

		label := labelForFileType(ft)
		result = append(result, indexEntry{
			ID:           id,
			ThreadID:     threadID,
			FilePath:     filePath,
			MessageIndex: i,
			Timestamp:    msg.Timestamp,
			FileType:     ft,
			Labels:       []string{label},
		})
	}

	return result, nil
}

func (c *Client) indexCallFile(
	filePath string, ft fileType,
) (*indexEntry, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()

	record, err := parseCallHTML(f)
	if err != nil {
		return nil, err
	}

	if record.CallType != 0 {
		ft = record.CallType
	}

	id := computeMessageID(
		ft.String(), record.Phone,
		record.Timestamp.Format(time.RFC3339Nano),
	)
	threadID := computeThreadID(
		ft, record.Phone, nil,
	)
	label := labelForFileType(ft)

	return &indexEntry{
		ID:        id,
		ThreadID:  threadID,
		FilePath:  filePath,
		Timestamp: record.Timestamp,
		FileType:  ft,
		Labels:    []string{label},
	}, nil
}

func nullStr(s string) sql.NullString {
	if s == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: s, Valid: true}
}

// durationSeconds converts an ISO 8601 time duration such as PT1M23S to
// whole seconds, or 0 when it does not parse.
func durationSeconds(iso string) int {
	rest, ok := strings.CutPrefix(iso, "PT")
	if !ok || rest == "" {
		return 0
	}
	d, err := time.ParseDuration(strings.ToLower(rest))
	if err != nil || d < 0 {
		return 0
	}
	return int(d / time.Second)
}

// formatDuration converts ISO 8601 duration to human-readable format.
func formatDuration(iso string) string {
	iso = strings.TrimPrefix(iso, "PT")
	var parts []string

	if i := strings.Index(iso, "H"); i >= 0 {
		parts = append(parts, iso[:i]+"h")
		iso = iso[i+1:]
	}
	if i := strings.Index(iso, "M"); i >= 0 {
		parts = append(parts, iso[:i]+"m")
		iso = iso[i+1:]
	}
	if before, _, ok := strings.Cut(iso, "S"); ok {
		parts = append(parts, before+"s")
	}

	if len(parts) == 0 {
		return "0s"
	}
	return strings.Join(parts, " ")
}
