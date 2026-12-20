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

func (a *storeAPIAdapter) archiveBeeperChat(ctx context.Context, id int64, change emailtags.ArchiveChange, grant *agentgrant.Grant, acquireWrite func(context.Context) (func(), error)) (*emailtags.ArchiveResult, error) {
	sourceID, chatID, err := a.store.MessageArchiveChatContext(ctx, id)
	if err != nil {
		return nil, err
	}
	source, err := a.store.GetSourceByIDContext(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if source.SourceType != sourceTypeBeeper {
		return nil, emailtags.Failure("stale_identity", "Beeper source changed", nil, nil)
	}
	if err := a.authorizeAction(ctx, grant, source, id); err != nil {
		return nil, err
	}
	if strings.HasPrefix(chatID, "msgvault-archive:") {
		return nil, emailtags.Failure("stale_identity", "Chat was archived by a source merge", nil, nil)
	}
	if !change.WholeChat {
		return nil, emailtags.Failure("invalid_request", "Beeper archives entire chats; set whole_chat=true", nil, nil)
	}
	if change.DryRun {
		return a.runBeeperArchive(ctx, id, source, chatID, change, false)
	}
	if acquireWrite != nil {
		release, err := acquireWrite(ctx)
		if err != nil {
			return nil, err
		}
		defer release()
	}
	execution, err := a.store.AcquireSyncExecutionContext(ctx, sourceID)
	if errors.Is(err, store.ErrSyncAlreadyActive) {
		return nil, emailtags.Failure("sync_active", "Cannot acquire Beeper source during sync", nil, err)
	}
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := execution.Release(); err != nil && a.logger != nil {
			a.logger.Error("release source after Beeper archive", "source_id", sourceID, "error", err)
		}
	}()
	locked, chat, err := a.store.MessageArchiveChatContext(ctx, id)
	if err != nil {
		return nil, err
	}
	current, err := a.store.GetSourceByIDContext(ctx, locked)
	if err != nil {
		return nil, err
	}
	if locked != sourceID || chat != chatID || current.Identifier != source.Identifier || current.SourceType != sourceTypeBeeper {
		return nil, emailtags.Failure("stale_identity", "Beeper chat identity changed", nil, nil)
	}
	if err := a.authorizeAction(ctx, grant, current, id); err != nil {
		return nil, err
	}
	action := emailtags.Action{Key: change.ActionKey, MessageID: id, SourceID: sourceID, Account: source.Identifier, ChatID: chatID, Provider: sourceTypeBeeper, Kind: "archive", Archived: change.Archived}
	result, receipt, err := runProviderAction(ctx, a.store, actionActor(grant), action, func(dispatch bool) (*emailtags.ArchiveResult, error) {
		return a.runBeeperArchive(ctx, id, current, chatID, change, dispatch)
	})
	if result != nil {
		result.Receipt = receipt
	}
	return result, err
}

func (a *storeAPIAdapter) runBeeperArchive(ctx context.Context, id int64, source *store.Source, chatID string, change emailtags.ArchiveChange, dispatch bool) (*emailtags.ArchiveResult, error) {
	sourceID := source.ID
	token, err := beeper.LoadToken(a.config.TokensDir())
	if err != nil {
		return nil, emailtags.Failure("provider_unavailable", "Cannot connect to Beeper", nil, err)
	}
	client := beeperClient(a.config, token)
	read := func() (*beeper.Chat, error) {
		chat, err := client.GetChat(ctx, chatID)
		if err != nil {
			return nil, emailtags.Failure("provider_unavailable", "Cannot read Beeper chat", nil, err)
		}
		if chat.ID != chatID || chat.AccountID != source.Identifier || chat.MergedIntoChatID != "" || chat.Merge != nil {
			return nil, emailtags.Failure("stale_identity", "Beeper chat identity changed; sync and retry", nil, nil)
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
	result := &emailtags.ArchiveResult{MessageID: id, SourceID: sourceID, ChatID: chatID, Archived: *change.Archived, Changed: *before.IsArchived != *change.Archived, DryRun: change.DryRun}
	if change.DryRun {
		return result, nil
	}
	if result.Changed && !dispatch {
		return nil, emailtags.Failure("verification_failed", "Beeper state does not match; repeat this key to retry", nil, nil)
	}
	if result.Changed {
		if err := client.ArchiveChat(ctx, chatID, *change.Archived); err != nil {
			if writeErr, ok := errors.AsType[*beeper.ArchiveWriteError](err); ok &&
				writeErr.Status >= http.StatusBadRequest && writeErr.Status < http.StatusInternalServerError &&
				writeErr.Status != http.StatusRequestTimeout && writeErr.Status != http.StatusTooManyRequests {
				return nil, emailtags.Failure("provider_write_failed", "Beeper rejected the archive request", nil, err)
			}
			return nil, emailtags.Failure("remote_unknown", "Beeper archive outcome is unknown; retry the desired state", nil, err)
		}
		after, err := read()
		if err != nil {
			return nil, emailtags.Failure("remote_unknown", "Cannot verify Beeper archive state; retry the desired state", nil, err)
		}
		if *after.IsArchived != *change.Archived {
			return nil, emailtags.Failure("verification_failed", "Beeper archive state did not match; retry the desired state", nil, nil)
		}
	}
	result.Verified = true
	return result, nil
}
