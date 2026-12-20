package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/draftlint"
	imaplib "go.kenn.io/msgvault/internal/imap"
	"go.kenn.io/msgvault/internal/microsoft"
	msgmime "go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/msmail"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

func (a *storeAPIAdapter) authorizeMSMailDraft(ctx context.Context, source *store.Source, from string) error {
	if err := authorizeDraftPolicy(msmail.SourceType, a.msmailDraftPolicy, source.ID, source.SourceType); err != nil {
		return err
	}
	address, sender, err := parseDraftSender(from)
	_, mailbox, mailErr := parseStoredMailbox(source.Identifier)
	if err != nil || mailErr != nil || address.Name != "" || sender != mailbox {
		return draftReplyError("invalid_from", errors.New("Graph drafts require the source mailbox as sender"))
	}
	manager, err := newGraphMailWriteManager(invocationFromContext(ctx), source)
	if err != nil {
		return draftReplyError("invalid_source", err)
	}
	granted, err := manager.HasScopes(source.Identifier)
	if err != nil || !granted {
		return draftReplyError("insufficient_scope", errors.New("Graph drafts require Mail.ReadWrite. Reauthorize with msgvault add-o365 <email> --graph --mail-write"))
	}
	return nil
}

type msmailDraftOutput struct {
	store.MSMailDraft
	Status       string              `json:"status"`
	Revision     int                 `json:"revision,omitzero"`
	RevisionKind string              `json:"revision_kind,omitempty"`
	Content      string              `json:"content,omitempty"`
	Guidance     string              `json:"guidance,omitempty"`
	Warnings     []draftlint.Warning `json:"warnings,omitempty"`
}

func (a *storeAPIAdapter) runMSMailDraft(ctx context.Context, target draftReplyTarget, draft imaplib.ReplyDraft, asJSON bool, emit func(api.CLIRunEvent) error) error {
	source := target.source
	execution, err := a.store.AcquireSyncExecutionContext(ctx, source.ID)
	if err != nil {
		if errors.Is(err, store.ErrSyncAlreadyActive) {
			return draftReplyError("sync_active", err)
		}
		return draftReplyError("sync_lock_failed", err)
	}
	// No message cache change until normal sync imports the draft.
	defer func() {
		if err := execution.Release(); err != nil && a.logger != nil {
			a.logger.Error("release Graph draft source", "source_id", source.ID, "error", err)
		}
	}()
	client, err := a.microsoftMailClient(ctx, source, true)
	if err != nil {
		return draftReplyError("provider_unavailable", err)
	}
	profile, err := microsoft.MailboxProfile(ctx, client.Client)
	if err != nil {
		return draftReplyError("provider_unavailable", err)
	}
	_, primary, err := parseStoredMailbox(profile.Mail)
	if err != nil || primary != store.NormalizeIdentifierForCompare(source.Identifier) {
		return draftReplyError("invalid_from", errors.New("the signed-in primary Graph mailbox must match the source and sender"))
	}
	out := msmailDraftOutput{MSMailDraft: store.MSMailDraft{SourceID: source.ID}, Warnings: target.lint.Warnings}
	receipt, err := client.CreateDraft(ctx, draft.Parsed)
	if err != nil {
		out.Status = "remote_unknown"
		out.Guidance = "Inspect Outlook Drafts before trying again."
		if msmail.DraftRejected(err) {
			out.Status = "remote_rejected"
			out.Guidance = "Graph draft was not saved."
		}
		_ = emitMSMailDraft(emit, cliStreamStderr, asJSON, out)
		return draftReplyError(out.Status, errors.New(out.Guidance))
	}
	out.ProviderID, out.ChangeKey = receipt.ID, receipt.ChangeKey
	snapshot := out.MSMailDraft
	snapshot.RawMIME = string(draft.Raw)
	// Record a successful remote write even if the caller disconnected.
	evidence, cancel := localDraftEvidenceContext(ctx)
	defer cancel()
	out.DraftID, err = a.store.PersistMSMailDraftContext(evidence, snapshot)
	if err != nil {
		out.Status = draftReplyStatusLocalFailed
		out.Guidance = "The Outlook draft was saved. Inspect Outlook Drafts before trying again."
		_ = emitMSMailDraft(emit, cliStreamStderr, asJSON, out)
		return draftReplyError(out.Status, err)
	}
	out.Status, out.Revision = draftReplyStatusCreated, 1
	err = emitMSMailDraft(emit, cliStreamStdout, asJSON, out)
	// Even a successful stream write can be buffered when the client disconnects.
	// Keep only the local handle so the owner can review the save without replay.
	if a.logger != nil {
		level := slog.LevelInfo
		if err != nil || ctx.Err() != nil || emit == nil {
			level = slog.LevelError
		}
		a.logger.Log(evidence, level, "Graph draft saved", "draft_id", out.DraftID)
	}
	if err != nil {
		return draftReplyError("output_failed", errors.New("Graph draft saved. Check the daemon log for the draft ID"))
	}
	return nil
}

func emitMSMailDraft(emit func(api.CLIRunEvent) error, stream string, asJSON bool, out msmailDraftOutput) error {
	if emit == nil {
		return nil
	}
	var data string
	var parsed *msgmime.Message
	if out.RawMIME != "" {
		var err error
		parsed, err = msgmime.Parse([]byte(out.RawMIME))
		if err != nil {
			return draftReplyError("draft_read_failed", err)
		}
		out.Content = parsed.BodyText
	}
	if asJSON {
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		data = string(raw) + "\n"
	} else {
		data = "Graph draft " + out.Status
		if out.DraftID != "" {
			data += fmt.Sprintf(" %s creation revision %d", textutil.SanitizeTerminal(out.DraftID), out.Revision)
		}
		if out.ProviderID != "" {
			data += fmt.Sprintf(" (provider ID %s, change key %s)", textutil.SanitizeTerminal(out.ProviderID), textutil.SanitizeTerminal(out.ChangeKey))
		}
		if out.Guidance != "" {
			data += ". " + out.Guidance
		}
		data += "\n" + draftLintText(draftlint.Result{Warnings: out.Warnings})
		if parsed != nil {
			data += fmt.Sprintf("From: %s\nTo: %s\nCc: %s\nBcc: %s\nSubject: %s\n\n",
				textutil.SanitizeTerminal(firstAddress(parsed.From)),
				textutil.SanitizeTerminal(strings.Join(addressStrings(parsed.To), ", ")),
				textutil.SanitizeTerminal(strings.Join(addressStrings(parsed.Cc), ", ")),
				textutil.SanitizeTerminal(strings.Join(addressStrings(parsed.Bcc), ", ")),
				textutil.SanitizeTerminal(parsed.Subject))
			data += textutil.SanitizeTerminalMultiline(out.Content) + "\n"
		}
	}
	return emit(api.CLIRunEvent{Type: stream, Data: data})
}
