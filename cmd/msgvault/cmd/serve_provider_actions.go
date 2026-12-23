package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"unicode"

	"github.com/google/uuid"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
)

// foldTagRune returns the least rune in the strings.EqualFold equivalence class.
func foldTagRune(r rune) rune {
	smallest := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		smallest = min(smallest, next)
	}
	return smallest
}

// Source and local message IDs are separate columns. A merge changes the source.
func providerActionRequest(kind string, target store.EmailTagTarget, change *emailtags.MessageTagChange, archived *bool) ([]byte, error) {
	var add, remove []string
	if change != nil {
		add, remove = slices.Clone(change.Add), slices.Clone(change.Remove)
		for _, tags := range [][]string{add, remove} {
			if emailtags.FoldsCase(target.Provider) {
				for i := range tags {
					tags[i] = strings.Map(foldTagRune, tags[i])
				}
			}
			slices.Sort(tags)
		}
	}
	messageID := target.SourceMessageID
	if target.OriginalSourceMessageID != "" {
		messageID = target.OriginalSourceMessageID
	}
	return json.Marshal(struct {
		Kind                               string
		Provider, SourceMessageID, Mailbox string
		UIDValidity, UID                   uint32
		Add, Remove                        []string
		Archived                           *bool
	}{kind, target.Provider, messageID, target.Mailbox, target.UIDValidity, target.UID, add, remove, archived})
}

// runProviderAction runs under source ownership. Recovery of unknown actions only reads.
func (a *storeAPIAdapter) runProviderAction(ctx context.Context, source *store.Source, target store.EmailTagTarget, change *emailtags.MessageTagChange, archive *emailtags.ArchiveChange, owner string) (*emailtags.MessageTagResult, bool, error) {
	kind, key := emailtags.KindEmailTags, ""
	var archived *bool
	if change != nil {
		key = change.ActionKey
	}
	if archive != nil {
		kind, key, archived = emailtags.KindGmailArchive, archive.ActionKey, archive.Archived
	}
	if key == "" {
		key = uuid.NewString()
	}
	request, err := providerActionRequest(kind, target, change, archived)
	if err != nil {
		return nil, false, err
	}
	action := store.ProviderAction{Receipt: emailtags.Receipt{ActionKey: key, Kind: kind}, SourceID: target.SourceID, Owner: owner, MessageID: target.ID, RequestJSON: string(request)}
	var row store.ProviderAction
	var run bool
	if target.OriginalSourceMessageID != "" {
		row, err = a.store.ReplayProviderActionContext(ctx, action)
	} else {
		row, run, err = a.store.BeginProviderActionContext(ctx, action)
	}
	if err != nil {
		code := "local_failed"
		if errors.Is(err, store.ErrProviderActionConflict) {
			code = "action_key_conflict"
		}
		return nil, false, emailtags.Failure(code, "Cannot begin provider action", nil, err)
	}
	attach := func(result *emailtags.MessageTagResult, err error) (*emailtags.MessageTagResult, bool, error) {
		if result != nil {
			result.Receipt = &row.Receipt
		}
		if err != nil {
			code := "remote_unknown"
			message := "Provider outcome is unknown; retry this action key to check it"
			if failure, ok := errors.AsType[*emailtags.MessageTagError](err); ok {
				code, message = failure.Code, failure.Message
			}
			failure := emailtags.Failure(code, message, result, err)
			failure.Receipt = &row.Receipt
			err = failure
		}
		return result, false, err
	}
	if row.Status == emailtags.StatusApplied {
		var result emailtags.MessageTagResult
		if err := json.Unmarshal([]byte(row.OutcomeJSON), &result); err != nil {
			return attach(nil, emailtags.Failure("local_failed", "Cannot read recorded provider outcome", nil, nil))
		}
		// Empty IMAP flags are omitted on the wire but represent a verified empty set.
		if result.Provider == "imap" && result.Flags == nil {
			result.Flags = []string{}
		}
		result.Receipt = &row.Receipt
		return &result, true, nil
	}
	mismatch := false
	var result *emailtags.MessageTagResult
	if run {
		result, err = a.providerMessageTags(ctx, source, target, change, archive, true)
	} else {
		result, err = a.providerMessageTags(ctx, source, target, nil, nil, false)
		if err == nil {
			matches := false
			if result != nil {
				if archive != nil {
					matches = !slices.Contains(result.Tags, "INBOX") == *archive.Archived
				} else {
					matches = emailtags.Verify(result.Tags, *change, emailtags.FoldsCase(target.Provider))
				}
			}
			if !matches {
				mismatch = true
				err = emailtags.Failure("verification_failed", "Provider state does not yet match the request; repeat this action key to apply what is missing", result, nil)
			}
		}
	}
	status, code := emailtags.StatusApplied, ""
	if err != nil {
		status, code = emailtags.StatusUnknown, "remote_unknown"
		if failure, ok := errors.AsType[*emailtags.MessageTagError](err); ok {
			code = failure.Code
			if run {
				switch code {
				case "invalid_tag", "provider_unavailable", "insufficient_scope", "unavailable_tag", "stale_identity", "unsupported_provider", "unsupported_keywords", "keywords_not_permitted", "archive_unsupported", "provider_write_failed", "provider_read_failed":
					status = emailtags.StatusFailed
				}
			} else if mismatch {
				status = emailtags.StatusFailed
			}
		}
	}
	if result != nil {
		result.MessageID, result.SourceID = target.ID, target.SourceID
	}
	outcome := ""
	if result != nil {
		snapshot := *result
		snapshot.AvailableTags, snapshot.Receipt = nil, nil
		// A replay must be able to create missing Gmail labels locally.
		if target.Provider == "gmail" {
			for _, tag := range result.AvailableTags {
				if slices.Contains(result.Tags, tag.ID) {
					snapshot.AvailableTags = append(snapshot.AvailableTags, tag)
				}
			}
		}
		encoded, encodeErr := json.Marshal(snapshot)
		if encodeErr != nil {
			return attach(result, emailtags.Failure("remote_unknown", "Cannot record provider outcome; retry this action key to check it", result, nil))
		}
		outcome = string(encoded)
	}
	evidenceCtx, cancel := localDraftEvidenceContext(ctx)
	defer cancel()
	finished, finishErr := a.store.FinishProviderActionContext(evidenceCtx, row, status, code, outcome)
	if finishErr != nil {
		return attach(result, emailtags.Failure("remote_unknown", "Cannot record provider outcome; retry this action key to check it", result, finishErr))
	}
	row = finished
	return attach(result, err)
}
