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
		convID, err := scoped.EnsureConversationWithTypeContext(ctx, source.ID, row.Conversation, "direct_chat", row.Conversation)
		if err != nil {
			retErr = err
			return summary, err
		}
		_, err = scoped.PersistMessageContext(ctx, &store.MessagePersistData{
			Message:      &store.Message{SourceID: source.ID, ConversationID: convID, SourceMessageID: row.SourceID, MessageType: SourceType, SentAt: sql.NullTime{Time: row.SentAt, Valid: true}, SenderID: sql.NullInt64{Int64: sender, Valid: true}, IsFromMe: strings.EqualFold(row.Sender, "me") || strings.EqualFold(row.Sender, identifier), Snippet: sql.NullString{String: row.Body, Valid: true}, SizeEstimate: int64(len(row.Body))},
			Conversation: &store.ConversationPersistData{SourceConversationID: row.Conversation, ConversationType: "direct_chat", Title: row.Conversation, Participants: []store.ConversationParticipantRef{{ParticipantID: sender, Role: "member"}}},
			BodyText:     sql.NullString{String: row.Body, Valid: true}, FTS: &store.FTSDoc{Body: row.Body},
		})
		if err != nil {
			retErr = err
			return summary, fmt.Errorf("persist message: %w", err)
		}
		summary.MessagesAdded++
	}
	if err := scoped.UpdateSyncCheckpoint(syncID, &store.Checkpoint{MessagesProcessed: summary.MessagesProcessed, MessagesAdded: summary.MessagesAdded}); err != nil {
		retErr = err
		return summary, err
	}
	return summary, nil
}
