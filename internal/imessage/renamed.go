package imessage

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

// renamedChat lists the conversations archived under a chat's older IDs.
type renamedChat struct {
	current string           // chat ID that new messages are filed under
	older   map[int64]string // conversation ID -> chat ID
}

// conversationKey returns the chat ID that msg's conversation is archived under.
func (c *Client) conversationKey(ctx context.Context, s *store.Store, sourceID int64, msg *messageRow, stored map[string]store.StoredMessage) (string, error) {
	// Load before the run creates conversations, so only earlier imports count as archived.
	if c.archivedChats == nil {
		ids, err := s.ListSourceConversationIDsContext(ctx, sourceID)
		if err != nil {
			return "", err
		}
		c.archivedChats, c.renamedChats = make(map[string]bool, len(ids)), map[string]renamedChat{}
		for _, id := range ids {
			c.archivedChats[id] = true
		}
	}
	messageID := strconv.FormatInt(msg.ROWID, 10)
	if msg.ChatGUID == nil {
		return "no-chat-" + messageID, nil
	}
	chat, ok := c.renamedChats[*msg.ChatGUID]
	if !ok {
		var err error
		if chat, err = c.resolveRenamedChat(ctx, s, sourceID, *msg.ChatROWID, *msg.ChatGUID); err != nil {
			return "", err
		}
		c.renamedChats[*msg.ChatGUID] = chat
	}
	if key, ok := chat.older[stored[messageID].ConversationID]; ok {
		return key, nil
	}
	return chat.current, nil
}

// goneChatConversation returns the conversation archived under key if chat.db no longer has that chat.
func (c *Client) goneChatConversation(ctx context.Context, s *store.Store, sourceID int64, key string) (int64, bool, error) {
	if !c.archivedChats[key] {
		return 0, false, nil
	}
	var live bool
	if err := c.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chat WHERE guid = ?)`, key).Scan(&live); err != nil {
		return 0, false, fmt.Errorf("check live chat: %w", err)
	}
	if live {
		return 0, false, nil
	}
	id, ok, err := s.LookupConversationIDContext(ctx, sourceID, key)
	if err != nil {
		return 0, false, fmt.Errorf("look up conversation: %w", err)
	}
	return id, ok, nil
}

// resolveRenamedChat finds the older IDs of a chat whose service prefix macOS 26 replaced with "any".
func (c *Client) resolveRenamedChat(ctx context.Context, s *store.Store, sourceID, chatROWID int64, guid string) (renamedChat, error) {
	chat := renamedChat{current: guid, older: map[int64]string{}}
	suffix, ok := strings.CutPrefix(guid, "any;")
	if !ok || c.archivedChats[guid] {
		return chat, nil
	}
	for _, prefix := range []string{"iMessage;", "SMS;", "RCS;"} {
		key := prefix + suffix
		id, ok, err := c.goneChatConversation(ctx, s, sourceID, key)
		if err != nil {
			return chat, err
		}
		if !ok {
			continue
		}
		if len(chat.older) == 0 {
			chat.current = key
		}
		chat.older[id] = key
	}
	if len(chat.older) < 2 {
		return chat, nil
	}

	// With several older IDs, follow the chat's newest archived message.
	rows, err := c.db.QueryContext(ctx,
		`SELECT message_id FROM chat_message_join WHERE chat_id = ? ORDER BY message_id DESC`, chatROWID)
	if err != nil {
		return chat, fmt.Errorf("query chat messages: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return chat, fmt.Errorf("scan chat message: %w", err)
		}
		stored, err := s.StoredMessagesContext(ctx, sourceID, rawFormatIMessage, []string{id})
		if err != nil {
			return chat, err
		}
		if key, ok := chat.older[stored[id].ConversationID]; ok {
			chat.current = key
			break
		}
	}
	return chat, rows.Err()
}
