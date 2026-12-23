package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
)

// runProviderAction runs under source ownership. Recovery of unknown actions only reads.
func (a *storeAPIAdapter) runProviderAction(ctx context.Context, source *store.Source, target store.EmailTagTarget, change *emailtags.MessageTagChange, archive *emailtags.ArchiveChange, owner string) (*emailtags.MessageTagResult, bool, error) {
	kind, key := emailtags.KindEmailTags, ""
	var add, remove []string
	var archived *bool
	if change != nil {
		key = change.ActionKey
		add, remove = slices.Clone(change.Add), slices.Clone(change.Remove)
		for _, tags := range [][]string{add, remove} {
			if emailtags.FoldsCase(target.Provider) {
				for i := range tags {
					tags[i] = strings.ToLower(tags[i])
				}
			}
			slices.Sort(tags)
		}
	}
	if archive != nil {
		kind, key, archived = emailtags.KindGmailArchive, archive.ActionKey, archive.Archived
	}
	if key == "" {
		key = uuid.NewString()
	}
	request, err := json.Marshal(struct {
		Kind        string
		Target      store.EmailTagTarget
		Add, Remove []string
		Archived    *bool
	}{kind, target, add, remove, archived})
	if err != nil {
		return nil, false, err
	}
	row, run, err := a.store.BeginProviderActionContext(ctx, store.ProviderAction{Receipt: emailtags.Receipt{ActionKey: key, Kind: kind}, SourceID: target.SourceID, Owner: owner, MessageID: target.ID, RequestJSON: string(request)})
	if err != nil {
		code := "local_failed"
		if errors.Is(err, store.ErrProviderActionConflict) {
			code = "action_key_conflict"
		}
		return nil, false, emailtags.Failure(code, "Cannot begin provider action", nil, nil)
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
			failure := emailtags.Failure(code, message, result, nil)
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
				case "provider_unavailable", "insufficient_scope", "unavailable_tag", "stale_identity", "unsupported_provider", "unsupported_keywords", "keywords_not_permitted", "archive_unsupported", "provider_write_failed", "provider_read_failed":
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
		return attach(result, emailtags.Failure("remote_unknown", "Cannot record provider outcome; retry this action key to check it", result, nil))
	}
	row = finished
	return attach(result, err)
}
