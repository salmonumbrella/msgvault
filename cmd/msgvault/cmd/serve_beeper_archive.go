package cmd

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
)

func (a *storeAPIAdapter) beeperChatTarget(ctx context.Context, id int64, grant *agentgrant.Grant) (*store.Source, string, error) {
	sourceID, chatID, err := a.store.MessageArchiveChatContext(ctx, id)
	if err != nil {
		return nil, "", err
	}
	source, err := a.store.GetSourceByIDContext(ctx, sourceID)
	if err != nil {
		return nil, "", err
	}
	if grant != nil {
		selected, ok := grant.MatchingSource(agentgrant.SourceRef{Type: source.SourceType, Identifier: source.Identifier})
		// A message-level sender filter cannot authorize a whole-chat mutation.
		if !ok || len(selected.IncomingSenderKeys) != 0 {
			return nil, "", emailtags.Failure("message_not_found", "Message not found", nil, nil)
		}
	}
	if strings.HasPrefix(chatID, "msgvault-archive:") {
		return nil, "", emailtags.Failure("stale_identity", "Chat was archived by a source merge", nil, nil)
	}
	return source, chatID, nil
}

func (a *storeAPIAdapter) beeperWriteClient() (*beeper.Client, error) {
	token, err := beeper.LoadToken(a.config.TokensDir())
	if err != nil {
		return nil, emailtags.Failure("provider_unavailable", "Cannot connect to Beeper", nil, err)
	}
	return beeperClient(a.config, token), nil
}

func liveBeeperChat(ctx context.Context, client *beeper.Client, chatID, account string) (*beeper.Chat, error) {
	chat, err := client.GetChat(ctx, chatID)
	if err != nil {
		return nil, emailtags.Failure("provider_unavailable", "Cannot read Beeper chat", nil, err)
	}
	if chat.ID != chatID || chat.AccountID != account || chat.MergedIntoChatID != "" || chat.Merge != nil {
		return nil, emailtags.Failure("stale_identity", "Beeper chat identity changed; sync and retry", nil, nil)
	}
	return chat, nil
}

func beeperWriteRejected(status int) bool {
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError &&
		status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

func (a *storeAPIAdapter) archiveBeeperChat(ctx context.Context, id int64, change emailtags.ArchiveChange, grant *agentgrant.Grant, _ func(context.Context) (func(), error)) (*emailtags.ArchiveResult, error) {
	source, chatID, err := a.beeperChatTarget(ctx, id, grant)
	if err != nil {
		return nil, err
	}
	if !change.WholeChat {
		return nil, emailtags.Failure("invalid_request", "Beeper archives entire chats; set whole_chat=true", nil, nil)
	}
	client, err := a.beeperWriteClient()
	if err != nil {
		return nil, err
	}
	read := func() (*beeper.Chat, error) {
		chat, err := liveBeeperChat(ctx, client, chatID, source.Identifier)
		if err != nil {
			return nil, err
		}
		if chat.IsArchived == nil {
			return nil, emailtags.Failure("archive_unsupported", "Beeper does not report chat archive state", nil, nil)
		}
		return chat, nil
	}
	before, err := read()
	if err != nil {
		return nil, err
	}
	result := &emailtags.ArchiveResult{MessageID: id, SourceID: source.ID, ChatID: chatID, Archived: *change.Archived, Changed: *before.IsArchived != *change.Archived, DryRun: change.DryRun}
	if change.DryRun {
		return result, nil
	}
	if result.Changed {
		if err := client.ArchiveChat(ctx, chatID, *change.Archived); err != nil {
			if writeErr, ok := errors.AsType[*beeper.ArchiveWriteError](err); ok &&
				beeperWriteRejected(writeErr.Status) {
				return nil, emailtags.Failure("provider_write_failed", "Beeper rejected the archive request", nil, err)
			}
			return nil, emailtags.Failure("remote_unknown", "Beeper archive outcome is unknown; retry the desired state", nil, err)
		}
		after, err := read()
		if err != nil {
			return nil, emailtags.Failure("remote_unknown", "Cannot verify Beeper archive state; retry the desired state", nil, err)
		}
		if *after.IsArchived != *change.Archived {
			return nil, emailtags.Failure("remote_unknown", "Beeper archive state did not match; retry the desired state", nil, nil)
		}
	}
	result.Verified = true
	return result, nil
}
