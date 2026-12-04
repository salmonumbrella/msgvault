package wechat

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go.kenn.io/msgvault/internal/store"
)

const SourceType = "wechat_export"

type Summary struct{ SourceID, MessagesAdded, MessagesProcessed, CallsSkipped int64 }

func Import(ctx context.Context, st *store.Store, identifier, path, timezone string) (*Summary, error) {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return nil, errors.New("source identifier is required")
	}
	rows, err := ParsePath(ctx, path, timezone)
	if err != nil {
		return nil, err
	}
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, identifier)
	if err != nil {
		return nil, fmt.Errorf("create WeChat source: %w", err)
	}
	syncID, err := st.StartSyncContext(ctx, source.ID, "import-wechat")
	if err != nil {
		return nil, fmt.Errorf("start WeChat import: %w", err)
	}
	scoped := st.ScopedToSync(source.ID, syncID)
	summary := &Summary{SourceID: source.ID}
	var retErr error
	defer func() {
		if retErr != nil {
			_ = scoped.FailSync(syncID, retErr.Error())
		} else {
			_ = scoped.CompleteSync(syncID, "")
		}
	}()
	participants := map[string]int64{}
	existing := map[string]struct{}{}
	messageRows, err := st.DB().QueryContext(ctx, st.Rebind("SELECT source_message_id FROM messages WHERE source_id = ?"), source.ID)
	if err != nil {
		retErr = err
		return nil, fmt.Errorf("list existing WeChat messages: %w", err)
	}
	for messageRows.Next() {
		var id string
		if err := messageRows.Scan(&id); err != nil {
			_ = messageRows.Close()
			retErr = err
			return nil, err
		}
		existing[id] = struct{}{}
	}
	if err := messageRows.Err(); err != nil {
		_ = messageRows.Close()
		retErr = err
		return nil, fmt.Errorf("read existing WeChat messages: %w", err)
	}
	if err := messageRows.Close(); err != nil {
		retErr = err
		return nil, err
	}
	conversationSenders := map[string]map[string]struct{}{}
	for _, row := range rows {
		if conversationSenders[row.Conversation] == nil {
			conversationSenders[row.Conversation] = map[string]struct{}{}
		}
		conversationSenders[row.Conversation][row.Sender] = struct{}{}
	}
	resolve := func(name string) (int64, error) {
		key := strings.TrimSpace(name)
		if id, ok := participants[key]; ok {
			return id, nil
		}
		id, e := scoped.EnsureParticipantByIdentifierContext(ctx, SourceType, "name:"+key, key)
		if e == nil {
			participants[key] = id
		}
		return id, e
	}
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			retErr = err
			return summary, err
		}
		if row.Call {
			summary.CallsSkipped++
			continue
		}
		summary.MessagesProcessed++
		sender, err := resolve(row.Sender)
		if err != nil {
			retErr = err
			return summary, fmt.Errorf("resolve sender: %w", err)
		}
		conversationType := classifyConversation(row.Conversation, len(conversationSenders[row.Conversation]))
		convID, err := scoped.EnsureConversationWithTypeContext(ctx, source.ID, row.Conversation, conversationType, row.Conversation)
		if err != nil {
			retErr = err
			return summary, err
		}
		_, err = scoped.PersistMessageContext(ctx, &store.MessagePersistData{
			Message:      &store.Message{SourceID: source.ID, ConversationID: convID, SourceMessageID: row.SourceID, MessageType: "wechat", SentAt: sql.NullTime{Time: row.SentAt, Valid: true}, SenderID: sql.NullInt64{Int64: sender, Valid: true}, IsFromMe: strings.EqualFold(row.Sender, "me") || strings.EqualFold(row.Sender, identifier), Snippet: sql.NullString{String: row.Body, Valid: true}, SizeEstimate: int64(len(row.Body))},
			Conversation: &store.ConversationPersistData{SourceConversationID: row.Conversation, ConversationType: conversationType, Title: row.Conversation, Participants: []store.ConversationParticipantRef{{ParticipantID: sender, Role: "member"}}, PreserveExistingParticipants: true},
			BodyText:     sql.NullString{String: row.Body, Valid: true}, FTS: &store.FTSDoc{Body: row.Body},
		})
		if err != nil {
			retErr = err
			return summary, fmt.Errorf("persist message: %w", err)
		}
		if _, ok := existing[row.SourceID]; !ok {
			summary.MessagesAdded++
		}
		existing[row.SourceID] = struct{}{}
	}
	if err := scoped.UpdateSyncCheckpoint(syncID, &store.Checkpoint{MessagesProcessed: summary.MessagesProcessed, MessagesAdded: summary.MessagesAdded}); err != nil {
		retErr = err
		return summary, err
	}
	return summary, nil
}

func classifyConversation(name string, senderCount int) string {
	if senderCount > 2 || strings.HasSuffix(strings.ToLower(name), "@chatroom") || strings.HasSuffix(strings.ToLower(name), "@im.chatroom") {
		return "group_chat"
	}
	return "direct_chat"
}
