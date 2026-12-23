package cmd

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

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
	if grant != nil {
		selected, ok := grant.MatchingSource(agentgrant.SourceRef{Type: source.SourceType, Identifier: source.Identifier})
		// A message-level sender filter cannot authorize a whole-chat mutation.
		if !ok || len(selected.IncomingSenderKeys) != 0 {
			return nil, emailtags.Failure("message_not_found", "Message not found", nil, nil)
		}
	}
	if strings.HasPrefix(chatID, "msgvault-archive:") {
		return nil, emailtags.Failure("stale_identity", "Chat was archived by a source merge", nil, nil)
	}
	if !change.WholeChat {
		return nil, emailtags.Failure("invalid_request", "Beeper archives entire chats; set whole_chat=true", nil, nil)
	}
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
	if !result.Changed {
		result.Verified = true
		return result, nil
	}
	if err := client.ArchiveChat(ctx, chatID, *change.Archived); err != nil {
		if writeErr, ok := errors.AsType[*beeper.ArchiveWriteError](err); ok &&
			writeErr.Status >= http.StatusBadRequest && writeErr.Status < http.StatusInternalServerError &&
			writeErr.Status != http.StatusRequestTimeout && writeErr.Status != http.StatusTooManyRequests {
			return nil, emailtags.Failure("provider_write_failed", "Beeper rejected the archive request", nil, err)
		}
		return nil, emailtags.Failure("remote_unknown", "Beeper archive outcome is unknown; retry the desired state", nil, err)
	}
	// Serialize the read-back with its save.
	save := a.config.Beeper.AccountIncluded(source.Identifier) && !source.HistoryOnly && source.MergedIntoSourceID == 0
	if save && acquireWrite != nil {
		release, err := acquireWrite(ctx)
		if err != nil {
			slog.Warn("Beeper archive write gate unavailable", "error", err)
			save = false
		} else {
			defer release()
		}
	}
	at := time.Now()
	verified, err := read()
	if err != nil {
		return nil, emailtags.Failure("remote_unknown", "Cannot verify Beeper archive state; retry the desired state", nil, err)
	}
	if *verified.IsArchived != *change.Archived {
		return nil, emailtags.Failure("remote_unknown", "Beeper archive state did not match; retry the desired state", nil, nil)
	}
	result.Verified = true
	if !save {
		return result, nil
	}
	// Keep verified evidence even if the caller disconnects after the write.
	evidenceCtx, cancel := localDraftEvidenceContext(ctx)
	defer cancel()
	_, marked, err := a.store.GetArchiveMarker(evidenceCtx, store.BeeperReanchorMarkerKey(sourceID))
	if err == nil && marked {
		return result, nil
	}
	if err == nil {
		err = a.store.ObserveProviderConversationsContext(evidenceCtx, sourceID, at, []store.ProviderConversationObservation{verified.Observation()}, nil)
	}
	if err != nil {
		slog.Warn("Could not save verified Beeper archive state", "error", err)
		return result, nil
	}
	a.refreshDraftCache(evidenceCtx, source)
	return result, nil
}
