package cmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/mail"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/draftlint"
	imaplib "go.kenn.io/msgvault/internal/imap"
	"go.kenn.io/msgvault/internal/microsoft"
	msgmime "go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/msmail"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

// Graph supplies an addr-spec, including any local-part quotes. Parse it
// inside angle brackets so names, groups and address lists are invalid.
func parseMSMailDraftMailbox(value string) (*mail.Address, string, error) {
	if !utf8.ValidString(value) || strings.TrimSpace(value) != value ||
		strings.IndexFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return nil, "", errors.New("invalid Graph mailbox")
	}
	address, err := mail.ParseAddress("<" + value + ">")
	if err != nil || address.Name != "" {
		return nil, "", errors.New("invalid Graph mailbox")
	}
	return address, store.NormalizeIdentifierForCompare(address.Address), nil
}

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

// Archive parsing folds mailbox case. Restore the original BuildCompose
// headers for validation, Graph submission and offline review.
func restoreMSMailDraftEnvelope(raw []byte, message *msgmime.Message) error {
	wire, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return fmt.Errorf("parse draft headers: %w", err)
	}
	for _, field := range []struct {
		name string
		dst  *[]msgmime.Address
	}{
		{"From", &message.From}, {"To", &message.To}, {"Cc", &message.Cc}, {"Bcc", &message.Bcc},
	} {
		addresses, err := wire.Header.AddressList(field.name)
		if errors.Is(err, mail.ErrHeaderNotPresent) {
			*field.dst = nil
			continue
		}
		if err != nil {
			return fmt.Errorf("parse draft %s: %w", field.name, err)
		}
		*field.dst = make([]msgmime.Address, len(addresses))
		for i, address := range addresses {
			(*field.dst)[i] = msgmime.Address{Name: address.Name, Email: address.Address}
		}
	}
	return nil
}

// net/mail removes local-part quotes. Format only at output time because
// draft lint already formats the parsed addresses itself.
func formatMSMailDraftRecipients(message *msgmime.Message) {
	for _, recipients := range [][]msgmime.Address{message.To, message.Cc, message.Bcc} {
		for i := range recipients {
			recipients[i].Email = draftMailbox(recipients[i].Email)
		}
	}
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
	_, primary, err := parseMSMailDraftMailbox(profile.Mail)
	if err != nil || len(draft.Parsed.From) != 1 || primary != store.NormalizeIdentifierForCompare(draft.Parsed.From[0].Email) {
		return draftReplyError("invalid_from", errors.New("the signed-in primary Graph mailbox must match the source and sender"))
	}
	out := msmailDraftOutput{SourceID: source.ID, Warnings: target.lint.Warnings}
	formatMSMailDraftRecipients(draft.Parsed)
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
		return draftReplyError("output_failed", errors.New("draft saved in Graph. Check the daemon log for the draft ID"))
	}
	return nil
}

// Render decoded names without re-encoding Unicode as MIME encoded-words.
func msmailDraftAddressList(addresses []msgmime.Address) string {
	values := make([]string, len(addresses))
	for i, address := range addresses {
		mailbox := draftMailbox(address.Email)
		name := address.Name
		if name == "" {
			values[i] = mailbox
			continue
		}
		if strings.ContainsAny(name, `()<>@,;:\".[]`) || strings.TrimSpace(name) != name {
			name = strconv.Quote(name)
		}
		values[i] = name + " <" + mailbox + ">"
	}
	return strings.Join(values, ", ")
}

func emitMSMailDraft(emit func(api.CLIRunEvent) error, stream string, asJSON bool, out msmailDraftOutput) error {
	if emit == nil {
		return nil
	}
	var data string
	var parsed *msgmime.Message
	if out.RawMIME != "" {
		var err error
		raw := []byte(out.RawMIME)
		parsed, err = msgmime.Parse(raw)
		if err != nil {
			return draftReplyError("draft_read_failed", err)
		}
		if !asJSON {
			if err := restoreMSMailDraftEnvelope(raw, parsed); err != nil {
				return draftReplyError("draft_read_failed", err)
			}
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
				textutil.SanitizeTerminal(msmailDraftAddressList(parsed.From)),
				textutil.SanitizeTerminal(msmailDraftAddressList(parsed.To)),
				textutil.SanitizeTerminal(msmailDraftAddressList(parsed.Cc)),
				textutil.SanitizeTerminal(msmailDraftAddressList(parsed.Bcc)),
				textutil.SanitizeTerminal(parsed.Subject))
			data += textutil.SanitizeTerminalMultiline(parsed.BodyText) + "\n"
		}
	}
	return emit(api.CLIRunEvent{Type: stream, Data: data})
}
