package cmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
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

func (a *storeAPIAdapter) authorizeMSMailDraft(ctx context.Context, source *store.Source) error {
	if err := authorizeDraftPolicy(msmail.SourceType, a.msmailDraftPolicy, source.ID, source.SourceType); err != nil {
		return err
	}
	manager, err := newGraphMailWriteManager(invocationFromContext(ctx), source)
	if err != nil {
		return draftReplyError("invalid_source", err)
	}
	granted, err := manager.HasScopes(source.Identifier)
	if err != nil || !granted {
		return draftReplyError("insufficient_scope", errors.New("drafts in Graph require Mail.ReadWrite. Reauthorize with msgvault add-o365 <email> --graph --mail-write"))
	}
	return nil
}

type msmailDraftOutput struct {
	store.MSMailDraft

	Status       string              `json:"status"`
	Revision     int                 `json:"revision,omitzero"`
	RevisionKind string              `json:"revision_kind,omitempty"`
	Content      *string             `json:"content,omitzero"`
	Guidance     string              `json:"guidance,omitempty"`
	Warnings     []draftlint.Warning `json:"warnings,omitempty"`
}

// Archive parsing folds mailbox case for matching. Graph needs the original
// recipient addresses from the headers rendered by BuildCompose.
func msmailDraftMessage(draft imaplib.ReplyDraft) (*msgmime.Message, error) {
	wire, err := mail.ReadMessage(bytes.NewReader(draft.Raw))
	if err != nil {
		return nil, fmt.Errorf("parse draft headers: %w", err)
	}
	message := *draft.Parsed
	for _, field := range []struct {
		name string
		dst  *[]msgmime.Address
	}{
		{"To", &message.To}, {"Cc", &message.Cc}, {"Bcc", &message.Bcc},
	} {
		value := wire.Header.Get(field.name)
		if value == "" {
			*field.dst = nil
			continue
		}
		addresses, err := mail.ParseAddressList(value)
		if err != nil {
			return nil, fmt.Errorf("parse draft %s: %w", field.name, err)
		}
		*field.dst = make([]msgmime.Address, len(addresses))
		for i, address := range addresses {
			(*field.dst)[i] = msgmime.Address{Name: address.Name, Email: address.Address}
		}
	}
	return &message, nil
}

func (a *storeAPIAdapter) runMSMailDraft(ctx context.Context, target draftReplyTarget, draft imaplib.ReplyDraft, asJSON bool, emit func(api.CLIRunEvent) error) error {
	message, err := msmailDraftMessage(draft)
	if err != nil {
		return draftReplyError("invalid_compose_metadata", err)
	}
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
	out := msmailDraftOutput{SourceID: source.ID, Warnings: target.lint.Warnings}
	receipt, err := client.CreateDraft(ctx, message)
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
		return draftReplyError("output_failed", errors.New("draft saved in Graph. Check the daemon log for the draft ID"))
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
		out.Content = &parsed.BodyText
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
			data += textutil.SanitizeTerminalMultiline(parsed.BodyText) + "\n"
		}
	}
	return emit(api.CLIRunEvent{Type: stream, Data: data})
}
