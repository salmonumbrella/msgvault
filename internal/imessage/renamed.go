package imessage

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

// renamedChats holds what one run knows about chats that macOS 26 renamed.
type renamedChats struct {
	archived  map[string]bool
	chosen    map[string]string
	refreshed map[int64]bool
}

// loadRenamedChats starts a run's state from the conversations the source already has.
func loadRenamedChats(ctx context.Context, s *store.Store, sourceID int64) (*renamedChats, error) {
	ids, err := s.ListSourceConversationIDsContext(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	renamed := &renamedChats{archived: make(map[string]bool, len(ids)), chosen: map[string]string{}, refreshed: map[int64]bool{}}
	for _, id := range ids {
		renamed.archived[id] = true
	}
	return renamed, nil
}

// macOS 26 can replace a chat's service prefix with "any".
func archivedChatGUIDs(guid string, archived map[string]bool) (found []string) {
	suffix, ok := strings.CutPrefix(guid, "any;")
	if !ok || archived[guid] {
		return nil
	}
	for _, prefix := range []string{"iMessage;", "SMS;", "RCS;"} {
		if candidate := prefix + suffix; archived[candidate] {
			found = append(found, candidate)
		}
	}
	return found
}

// conversationKey returns the source conversation ID that msg belongs in.
func (c *Client) conversationKey(ctx context.Context, s *store.Store, sourceID int64, msg *messageRow, renamed *renamedChats) (string, error) {
	if msg.ChatGUID == nil {
		return "no-chat-" + strconv.FormatInt(msg.ROWID, 10), nil
	}
	guid := *msg.ChatGUID
	if key, ok := renamed.chosen[guid]; ok {
		return key, nil
	}
	older := archivedChatGUIDs(guid, renamed.archived)
	switch len(older) {
	case 0:
		return guid, nil
	case 1:
		return older[0], nil
	}
	key, err := c.followChatHistory(ctx, s, sourceID, *msg.ChatROWID, older)
	if err != nil {
		return "", fmt.Errorf("follow renamed chat: %w", err)
	}
	renamed.chosen[guid] = key
	return key, nil
}

// followChatHistory picks the candidate holding the chat's newest archived message, else the first.
func (c *Client) followChatHistory(ctx context.Context, s *store.Store, sourceID, chatROWID int64, candidates []string) (string, error) {
	keys := make(map[int64]string, len(candidates))
	for _, key := range candidates {
		id, ok, err := s.LookupConversationIDContext(ctx, sourceID, key)
		if err != nil {
			return "", err
		}
		if ok {
			keys[id] = key
		}
	}
	messageIDs, err := c.chatMessageIDs(ctx, chatROWID)
	if err != nil {
		return "", err
	}
	for chunk := range slices.Chunk(messageIDs, sqliteBindChunkSize) {
		stored, err := s.StoredMessagesContext(ctx, sourceID, rawFormatIMessage, chunk)
		if err != nil {
			return "", err
		}
		for _, id := range chunk {
			if key, ok := keys[stored[id].ConversationID]; ok {
				return key, nil
			}
		}
	}
	return candidates[0], nil
}

// chatMessageIDs lists the chat's source message IDs, newest first.
func (c *Client) chatMessageIDs(ctx context.Context, chatROWID int64) ([]string, error) {
	rows, err := c.db.QueryContext(ctx,
		`SELECT message_id FROM chat_message_join WHERE chat_id = ? ORDER BY message_id DESC`, chatROWID)
	if err != nil {
		return nil, fmt.Errorf("query chat messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var ids []string
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan chat message: %w", err)
		}
		ids = append(ids, strconv.FormatInt(id, 10))
	}
	return ids, rows.Err()
}

// keepStoredHistory keeps a stored message in its own history when service chats become one.
func (c *Client) keepStoredHistory(
	ctx context.Context, s *store.Store, sourceID int64, msg *messageRow, chatGUID string,
	existing store.StoredMessage, convID int64, renamed *renamedChats,
	phoneCache, emailCache map[string]int64, summary *ImportSummary,
) (int64, error) {
	_, suffix, _ := strings.Cut(chatGUID, ";")
	_, archivedChat := archivedGUIDs(existing.Raw)
	_, filed, ok := strings.Cut(archivedChat, ";")
	if !ok || filed != suffix {
		return convID, nil
	}
	kept := existing.ConversationID
	if kept != convID && !renamed.refreshed[kept] {
		if err := c.refreshKeptConversation(ctx, s, sourceID, msg, chatGUID, kept, phoneCache, emailCache, summary); err != nil {
			return 0, fmt.Errorf("refresh kept conversation: %w", err)
		}
		renamed.refreshed[kept] = true
	}
	return kept, nil
}

// refreshKeptConversation gives a kept conversation the chat's current size, title and roster.
func (c *Client) refreshKeptConversation(
	ctx context.Context, s *store.Store, sourceID int64, msg *messageRow, chatGUID string, convID int64,
	phoneCache, emailCache map[string]int64, summary *ImportSummary,
) error {
	if msg.ChatROWID != nil {
		count, err := c.chatParticipantCount(ctx, s, convID, *msg.ChatROWID)
		if err != nil {
			return err
		}
		// The count is cached per chat, so record it on this conversation too.
		if err := s.SetConversationMemberCountContext(ctx, convID, count); err != nil {
			return fmt.Errorf("%w: %w", errAttachmentStore, err)
		}
	}
	convType, title := chatTitle(msg, chatGUID)
	if title != "" {
		if err := s.SetConversationTitle(ctx, sourceID, convID, title); err != nil {
			return fmt.Errorf("set conversation title: %w", err)
		}
	}
	return c.linkRoster(ctx, s, sourceID, msg, convID, convType, title, phoneCache, emailCache, summary)
}
