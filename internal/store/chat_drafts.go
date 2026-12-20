package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/sourcescope"
)

// ChatDraftIDPrefix marks draft IDs owned by the local chat draft table.
const ChatDraftIDPrefix = "chat-draft-"

// ChatDraft is unsent text kept in msgvault for one archived chat conversation.
// Native keys are copied at creation so a later mapping
// repair cannot retarget it.
type ChatDraft struct {
	Audience string
	ChatwootDestination
	DraftID                string
	SourceID               int64
	SourceType             string
	SourceIdentifier       string
	ConversationID         int64
	SourceConversationID   string
	ConversationType       string
	ReplyToSourceMessageID string
	Body                   string
	Revision               int64
}

// ChatDraftAuthorizer vets a conversation's source before its drafts are
// written or listed and returns the incoming sender restriction for replies.
type ChatDraftAuthorizer func(sourceType, identifier string) ([]string, error)

var (
	ErrChatDraftNotFound           = errors.New("chat draft not found")
	ErrChatDraftRevisionConflict   = errors.New("chat draft revision conflict")
	ErrChatDraftInvalidDestination = errors.New("invalid chat draft destination")
	ErrChatDraftUnsupportedSource  = errors.New("unsupported chat draft source")
)

const chatDraftSelect = `
	SELECT d.draft_id, d.source_id, s.source_type, s.identifier, d.conversation_id,
	       d.source_conversation_id, d.conversation_type,
	       COALESCE(d.reply_to_source_message_id, ''), d.body, d.revision,
	       COALESCE(d.audience, ''), COALESCE(d.contact_id, 0), COALESCE(d.channel, '')
	FROM chat_drafts d JOIN sources s ON s.id = d.source_id
`

type chatDraftDestination struct {
	sourceID         int64
	sourceType       string
	identifier       string
	nativeID         sql.NullString
	conversationType sql.NullString
	metadata         sql.NullString
	incomingSenders  []string
}

func loadChatDraftDestination(
	ctx context.Context, q contextRowQuerier, conversationID int64, authorize ChatDraftAuthorizer,
) (chatDraftDestination, error) {
	var dest chatDraftDestination
	err := q.QueryRowContext(ctx, `
		SELECT c.source_id, s.source_type, s.identifier, c.source_conversation_id, c.conversation_type, c.metadata
		FROM conversations c JOIN sources s ON s.id = c.source_id
		WHERE c.id = ?
	`, conversationID).Scan(&dest.sourceID, &dest.sourceType, &dest.identifier, &dest.nativeID, &dest.conversationType, &dest.metadata)
	if errors.Is(err, sql.ErrNoRows) {
		return dest, fmt.Errorf("conversation %d: %w", conversationID, ErrChatDraftInvalidDestination)
	}
	if err != nil {
		return dest, fmt.Errorf("read chat draft conversation: %w", err)
	}
	dest.incomingSenders, err = authorize(dest.sourceType, dest.identifier)
	if err != nil {
		return dest, err
	}
	switch dest.sourceType {
	case "slack", "slackdump", "teams", "discord", "chatwoot":
	default:
		return dest, fmt.Errorf("source type %q: %w", dest.sourceType, ErrChatDraftUnsupportedSource)
	}
	return dest, nil
}

// ValidChatwootAudience requires an explicit choice for a reply or internal note.
func ValidChatwootAudience(audience string) bool {
	return audience == "customer" || audience == "private-note"
}

// ResolveChatDraftContext checks the same destination and reply target as create,
// without starting a write transaction or allocating a draft ID.
func (s *Store) ResolveChatDraftContext(ctx context.Context, conversationID, replyToMessageID int64, audience string, authorize ChatDraftAuthorizer) (ChatDraft, error) {
	return s.resolveChatDraftContext(ctx, s.db, conversationID, replyToMessageID, audience, authorize)
}

func (s *Store) resolveChatDraftContext(ctx context.Context, q contextRowQuerier, conversationID, replyToMessageID int64, audience string, authorize ChatDraftAuthorizer) (ChatDraft, error) {
	dest, err := loadChatDraftDestination(ctx, q, conversationID, authorize)
	if err != nil {
		return ChatDraft{}, err
	}
	if strings.TrimSpace(dest.nativeID.String) == "" || strings.TrimSpace(dest.conversationType.String) == "" {
		return ChatDraft{}, fmt.Errorf("conversation %d has no source key: %w", conversationID, ErrChatDraftInvalidDestination)
	}
	var metadata struct {
		Destination ChatwootDestination `json:"chatwoot"`
	}
	if dest.sourceType == "chatwoot" {
		if !ValidChatwootAudience(audience) {
			return ChatDraft{}, fmt.Errorf("Chatwoot requires --audience customer or private-note: %w", ErrChatDraftInvalidDestination)
		}
		id, err := strconv.ParseInt(dest.nativeID.String, 10, 64)
		if err != nil || id <= 0 || strconv.FormatInt(id, 10) != dest.nativeID.String || dest.conversationType.String != "direct_chat" {
			return ChatDraft{}, fmt.Errorf("invalid Chatwoot conversation: %w", ErrChatDraftInvalidDestination)
		}
		if dest.metadata.String != "" {
			if err := json.Unmarshal([]byte(dest.metadata.String), &metadata); err != nil {
				return ChatDraft{}, fmt.Errorf("decode Chatwoot destination: %w", err)
			}
		}
	} else if audience != "" {
		return ChatDraft{}, fmt.Errorf("--audience requires Chatwoot: %w", ErrChatDraftInvalidDestination)
	}
	var reply sql.NullString
	if replyToMessageID != 0 {
		// A grant restricted to some incoming senders may reply only to them.
		var scope string
		args := []any{replyToMessageID, conversationID}
		if len(dest.incomingSenders) > 0 {
			replyCtx := sourcescope.WithIncomingSenders(ctx, map[int64][]string{dest.sourceID: dest.incomingSenders})
			clause, senderArgs := s.incomingScopeClause(replyCtx, "m.id", "m.source_id")
			scope, args = clause, append(args, senderArgs...)
		}
		err := q.QueryRowContext(ctx, `SELECT m.source_message_id FROM messages m WHERE m.id = ? AND m.conversation_id = ?`+scope, args...).Scan(&reply)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return ChatDraft{}, fmt.Errorf("read chat draft reply target: %w", err)
		}
		if strings.TrimSpace(reply.String) == "" {
			return ChatDraft{}, fmt.Errorf("reply target %d: %w", replyToMessageID, ErrChatDraftInvalidDestination)
		}
	}
	return ChatDraft{
		Audience: audience, ChatwootDestination: metadata.Destination,
		SourceID: dest.sourceID, SourceType: dest.sourceType, SourceIdentifier: dest.identifier,
		ConversationID: conversationID, SourceConversationID: dest.nativeID.String,
		ConversationType: dest.conversationType.String, ReplyToSourceMessageID: reply.String,
	}, nil
}

// CreateChatDraftContext stores unsent text for an archived conversation
// without writing an archive message or contacting a provider.
func (s *Store) CreateChatDraftContext(
	ctx context.Context, conversationID, replyToMessageID int64, body, audience string, authorize ChatDraftAuthorizer,
) (ChatDraft, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return ChatDraft{}, fmt.Errorf("generate chat draft ID: %w", err)
	}
	draftID := ChatDraftIDPrefix + hex.EncodeToString(raw[:])
	var draft ChatDraft
	err := s.withTxOptionsContext(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, func(tx *loggedTx) error {
		destination, err := s.resolveChatDraftContext(ctx, tx, conversationID, replyToMessageID, audience, authorize)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf(`
			INSERT INTO chat_drafts (
				draft_id, source_id, conversation_id, source_conversation_id,
				conversation_type, reply_to_source_message_id, body, revision,
				audience, contact_id, channel, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, %s, %s)
		`, s.dialect.ContentChangedNow(), s.dialect.Now()), draftID, destination.SourceID, conversationID,
			destination.SourceConversationID, destination.ConversationType, nullIfEmpty(destination.ReplyToSourceMessageID), body,
			nullIfEmpty(destination.Audience), nullInt64(destination.ContactID), nullIfEmpty(destination.Channel)); err != nil {
			return fmt.Errorf("insert chat draft: %w", err)
		}
		draft, err = loadChatDraft(ctx, tx, draftID)
		return err
	})
	return draft, err
}

// ListChatDraftsContext returns a conversation's local drafts, oldest first,
// so a lost draft ID can be found again.
func (s *Store) ListChatDraftsContext(
	ctx context.Context, conversationID int64, authorize ChatDraftAuthorizer,
) ([]ChatDraft, error) {
	if _, err := loadChatDraftDestination(ctx, s.db, conversationID, authorize); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, chatDraftSelect+`
		WHERE d.conversation_id = ? ORDER BY d.created_at, d.draft_id
	`, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list chat drafts: %w", err)
	}
	defer func() { _ = rows.Close() }()
	drafts := []ChatDraft{}
	for rows.Next() {
		draft, err := scanChatDraft(rows)
		if err != nil {
			return nil, fmt.Errorf("read chat draft: %w", err)
		}
		drafts = append(drafts, draft)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list chat drafts: %w", err)
	}
	return drafts, nil
}

// GetChatDraftContext reads one local draft.
func (s *Store) GetChatDraftContext(ctx context.Context, draftID string) (ChatDraft, error) {
	return loadChatDraft(ctx, s.db, draftID)
}

// UpdateChatDraftContext replaces the body when expectedRevision is current.
func (s *Store) UpdateChatDraftContext(
	ctx context.Context, draftID string, expectedRevision int64, body string,
) (ChatDraft, error) {
	var draft ChatDraft
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		result, err := tx.ExecContext(ctx, fmt.Sprintf(`
			UPDATE chat_drafts SET body = ?, revision = revision + 1, updated_at = %s
			WHERE draft_id = ? AND revision = ?
		`, s.dialect.Now()), body, draftID, expectedRevision)
		if err := chatDraftWriteResult(ctx, tx, draftID, result, err); err != nil {
			return err
		}
		draft, err = loadChatDraft(ctx, tx, draftID)
		return err
	})
	return draft, err
}

// DeleteChatDraftContext removes the draft when expectedRevision is current.
func (s *Store) DeleteChatDraftContext(ctx context.Context, draftID string, expectedRevision int64) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		result, err := tx.ExecContext(ctx, `
			DELETE FROM chat_drafts WHERE draft_id = ? AND revision = ?
		`, draftID, expectedRevision)
		return chatDraftWriteResult(ctx, tx, draftID, result, err)
	})
}

// chatDraftWriteResult tells a missing draft from a stale revision after a
// conditional write matched no row.
func chatDraftWriteResult(ctx context.Context, tx *loggedTx, draftID string, result sql.Result, err error) error {
	if err != nil {
		return fmt.Errorf("write chat draft: %w", err)
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check chat draft write: %w", err)
	}
	if rows > 0 {
		return nil
	}
	if _, err := loadChatDraft(ctx, tx, draftID); err != nil {
		return err
	}
	return fmt.Errorf("draft %q: %w", draftID, ErrChatDraftRevisionConflict)
}

func scanChatDraft(row scanner) (ChatDraft, error) {
	var draft ChatDraft
	err := row.Scan(
		&draft.DraftID, &draft.SourceID, &draft.SourceType, &draft.SourceIdentifier,
		&draft.ConversationID, &draft.SourceConversationID, &draft.ConversationType,
		&draft.ReplyToSourceMessageID, &draft.Body, &draft.Revision, &draft.Audience, &draft.ContactID, &draft.Channel,
	)
	return draft, err
}

func loadChatDraft(ctx context.Context, q contextRowQuerier, draftID string) (ChatDraft, error) {
	draft, err := scanChatDraft(q.QueryRowContext(ctx, chatDraftSelect+`WHERE d.draft_id = ?`, draftID))
	if errors.Is(err, sql.ErrNoRows) {
		return ChatDraft{}, fmt.Errorf("draft %q: %w", draftID, ErrChatDraftNotFound)
	}
	if err != nil {
		return ChatDraft{}, fmt.Errorf("load chat draft %q: %w", draftID, err)
	}
	return draft, nil
}
