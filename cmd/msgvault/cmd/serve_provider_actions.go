package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
)

func actionActor(grant *agentgrant.Grant) string {
	if grant == nil {
		return "owner"
	}
	return "grant:" + grant.ID
}

// runProviderAction holds no transaction during provider I/O. The caller owns
// the source through finalization. A previous claim only permits observation.
func runProviderAction[T any](ctx context.Context, s *store.Store, actor string, action emailtags.Action, run func(dispatch bool) (*T, error)) (*T, *emailtags.Receipt, error) {
	key, err := emailtags.ActionKey(action.Key)
	if err != nil {
		return nil, nil, err
	}
	action.Key = key
	p, dispatch, err := s.BeginProviderActionContext(ctx, actor, action)
	if err != nil {
		return nil, nil, err
	}
	r := &p.Receipt
	if r.Status == emailtags.Applied {
		return replayProviderAction[T](p.Outcome, r)
	}
	result, err := run(dispatch)
	status, code, outcome := emailtags.Applied, "", ""
	failure, typed := errors.AsType[*emailtags.MessageTagError](err)
	if err != nil {
		if !typed {
			failure = emailtags.Failure("remote_unknown", "Provider outcome uncertain; check provider-actions before retrying", nil, err)
		}
		code = failure.Code
		switch {
		case code == tagSaveFailed:
		case code == "verification_failed" && failure.Cause == nil:
			status = emailtags.Failed
		case !dispatch || code == "remote_unknown" || code == "verification_failed":
			status = emailtags.Unknown
		default:
			status = emailtags.Failed
		}
	}
	if status == emailtags.Applied {
		var snapshot any = result
		if tags, ok := any(result).(*emailtags.MessageTagResult); ok {
			compact := *tags
			compact.AvailableTags = nil
			if action.Archived != nil {
				compact.Before = inboxOnly(tags.Before)
				compact.Tags = inboxOnly(tags.Tags)
			}
			snapshot = compact
		}
		data, encodeErr := json.Marshal(snapshot)
		if encodeErr != nil {
			status, code = emailtags.Unknown, "remote_unknown"
			failure = emailtags.Failure(code, "Cannot encode provider outcome; check provider-actions", nil, encodeErr)
		} else {
			outcome = string(data)
		}
	}
	evidence, cancel := localDraftEvidenceContext(ctx)
	defer cancel()
	if finishErr := s.FinishProviderActionContext(evidence, p, status, code, outcome); finishErr != nil {
		failure = emailtags.Failure("remote_unknown", "Cannot record provider outcome; check provider-actions before retrying", nil, errors.Join(err, finishErr))
	}
	if failure != nil {
		failure.Receipt = r
		return result, r, failure
	}
	return result, r, nil
}

func inboxOnly(tags []string) []string {
	if slices.Contains(tags, "INBOX") {
		return []string{"INBOX"}
	}
	return []string{}
}

func verifyAction(action emailtags.Action, result *emailtags.MessageTagResult, dispatch bool) error {
	if result == nil || !result.Verified || result.DryRun || result.Provider != action.Provider {
		return emailtags.Failure("remote_unknown", "No verified provider state", result, nil)
	}
	// Providers verify dispatched changes. IMAP also verifies observations
	// against the permanent flags advertised by SELECT.
	if dispatch || action.Provider == sourceTypeIMAP {
		return nil
	}
	var matched bool
	if action.Archived != nil {
		matched = *action.Archived != slices.Contains(result.Tags, "INBOX")
	} else {
		matched = emailtags.Verify(result.Tags, emailtags.MessageTagChange{Add: action.Add, Remove: action.Remove}, action.Provider != "gmail")
	}
	if !matched {
		return emailtags.Failure("verification_failed", "Provider state does not match; repeat this key to retry", result, nil)
	}
	return nil
}

func (a *storeAPIAdapter) ListProviderActions(ctx context.Context, q emailtags.ActionQuery, grant *agentgrant.Grant) (*emailtags.ActionList, error) {
	var target emailtags.Action
	actor := ""
	if grant != nil {
		actor = actionActor(grant)
	}
	if grant != nil || q.MessageID != 0 {
		message, err := a.store.MessageActionTargetContext(ctx, q.MessageID)
		if err != nil {
			if grant != nil && errors.Is(err, store.ErrMessageNotFound) {
				return nil, emailtags.Failure("message_not_found", "Message not found", nil, nil)
			}
			return nil, err
		}
		source, err := a.store.GetSourceByIDContext(ctx, message.SourceID)
		if err != nil {
			return nil, err
		}
		if err := a.authorizeAction(ctx, grant, source, q.MessageID); err != nil {
			return nil, err
		}
		target.SourceID, target.Account, target.Provider, target.ProviderMessageID = source.ID, source.Identifier, message.Provider, message.SourceMessageID
		if message.Provider == sourceTypeBeeper {
			sourceID, chat, err := a.store.MessageHistoryChatContext(ctx, q.MessageID)
			if err != nil {
				return nil, err
			}
			if sourceID != source.ID || strings.HasPrefix(chat, "msgvault-archive:") {
				return nil, emailtags.Failure("message_not_found", "Message not found", nil, nil)
			}
			target.ChatID, target.ProviderMessageID = chat, ""
		}
	}
	return a.store.ListProviderActionsContext(ctx, q, actor, target)
}

func replayProviderAction[T any](outcome string, r *emailtags.Receipt) (*T, *emailtags.Receipt, error) {
	var replay T
	if err := json.Unmarshal([]byte(outcome), &replay); err != nil {
		failure := emailtags.Failure("local_failed", "Cannot load applied action result", nil, err)
		failure.Receipt = r
		return nil, r, failure
	}
	if tags, ok := any(&replay).(*emailtags.MessageTagResult); ok {
		tags.AvailableTagsOmitted = true
		if r.LastError == tagSaveFailed {
			failure := tagSaveFailure(tags, nil)
			failure.Receipt = r
			return &replay, r, failure
		}
	}
	return &replay, r, nil
}
