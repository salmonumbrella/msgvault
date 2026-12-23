package cmd

import (
	"context"
	"errors"
	"math/big"
	"slices"

	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/emailtags"
)

func snapshotBeeperStateWrites(cfg *config.Config) []config.BeeperStateWrite {
	if cfg == nil {
		return nil
	}
	rows := slices.Clone(cfg.Beeper.StateWrites)
	for i := range rows {
		rows[i].Allow = slices.Clone(rows[i].Allow)
	}
	return rows
}

func beeperReadState(chat *beeper.Chat) emailtags.ReadState {
	marked := chat.IsMarkedUnread != nil && *chat.IsMarkedUnread
	return emailtags.ReadState{Read: !marked && *chat.UnreadCount == 0, UnreadCount: *chat.UnreadCount}
}

// A partial read can leave newer messages unread. Sort keys are decimal
// strings and need not fit in a machine integer.
func beeperReadDone(chat *beeper.Chat, read bool, bound *big.Int) bool {
	state := beeperReadState(chat)
	if !read {
		return !state.Read
	}
	if state.Read || bound == nil || (chat.IsMarkedUnread != nil && *chat.IsMarkedUnread) {
		return state.Read
	}
	marker, ok := new(big.Int).SetString(chat.LastReadMessageSortKey, 10)
	return ok && marker.Cmp(bound) >= 0
}

func (a *storeAPIAdapter) MarkMessageRead(ctx context.Context, id int64, change emailtags.ReadChange, grant *agentgrant.Grant) (*emailtags.ReadResult, error) {
	source, chatID, err := a.beeperChatTarget(ctx, id, grant)
	if err != nil {
		return nil, err
	}
	if source.SourceType != sourceTypeBeeper {
		return nil, emailtags.Failure("unsupported_provider", "Only Beeper supports chat read state", nil, nil)
	}
	if change.Read == nil || change.All && !*change.Read {
		return nil, emailtags.Failure("invalid_request", "read is required and all requires read=true", nil, nil)
	}
	read := *change.Read
	action := "read"
	if !read {
		action = "unread"
	}
	if !slices.ContainsFunc(a.beeperStateWrites, func(row config.BeeperStateWrite) bool {
		return row.SourceID == source.ID && row.Enabled && slices.Contains(row.Allow, action)
	}) {
		return nil, emailtags.Failure("state_write_disabled", "Beeper "+action+" is disabled for this source", nil, nil)
	}
	client, err := a.beeperWriteClient()
	if err != nil {
		return nil, err
	}
	fetch := func() (*beeper.Chat, error) {
		chat, err := liveBeeperChat(ctx, client, chatID, source.Identifier)
		if err != nil {
			return nil, err
		}
		caps := chat.Capabilities
		if chat.UnreadCount == nil || (!read && caps != nil && caps.MarkAsUnread != nil && !*caps.MarkAsUnread) {
			return nil, emailtags.Failure("state_unsupported", "Beeper does not support this read state operation", nil, nil)
		}
		return chat, nil
	}
	chat, err := fetch()
	if err != nil {
		return nil, err
	}
	var bound *big.Int
	var messageID string
	if read && !change.All {
		msg, err := a.store.GetMessageContext(ctx, id)
		if err != nil {
			return nil, err
		}
		if msg.SourceID != source.ID || msg.SourceConversationID != chatID {
			return nil, emailtags.Failure("stale_identity", "Message changed chats", nil, nil)
		}
		messageID = msg.SourceMessageID
		if messageID == "" {
			return nil, emailtags.Failure("invalid_request", "Missing Beeper message ID", nil, nil)
		}
		live, err := client.VerifyArchivedMessage(ctx, chatID, messageID, msg.SentAt)
		switch {
		case errors.Is(err, beeper.ErrNotFound):
			return nil, emailtags.Failure("invalid_request", "Beeper cannot find this message", nil, err)
		case errors.Is(err, beeper.ErrArchivedMessageMismatch):
			return nil, emailtags.Failure("stale_identity", "Beeper message identity changed", nil, err)
		case err != nil:
			return nil, emailtags.Failure("provider_unavailable", "Cannot verify Beeper message", nil, err)
		}
		var ok bool
		bound, ok = new(big.Int).SetString(live.SortKey, 10)
		if !ok {
			return nil, emailtags.Failure("state_unsupported", "Beeper did not report a numeric message sort key", nil, nil)
		}
	}
	result := &emailtags.ReadResult{MessageID: id, SourceID: source.ID, ChatID: chatID, Before: beeperReadState(chat), Changed: !beeperReadDone(chat, read, bound), DryRun: change.DryRun}
	if change.DryRun {
		return result, nil
	}
	if result.Changed {
		if read {
			err = client.MarkChatRead(ctx, chatID, messageID)
		} else {
			err = client.MarkChatUnread(ctx, chatID)
		}
		if err != nil {
			if failure, ok := errors.AsType[*beeper.WriteError](err); ok && beeperWriteRejected(failure.Status) {
				return nil, emailtags.Failure("provider_write_failed", "Beeper rejected the read state change", nil, err)
			}
			return nil, emailtags.Failure("remote_unknown", "Beeper read state outcome is unknown", nil, err)
		}
		chat, err = fetch()
		if err != nil || !beeperReadDone(chat, read, bound) {
			return nil, emailtags.Failure("remote_unknown", "Cannot verify Beeper read state", nil, err)
		}
	}
	after := beeperReadState(chat)
	result.After = &after
	result.Verified = true
	return result, nil
}
