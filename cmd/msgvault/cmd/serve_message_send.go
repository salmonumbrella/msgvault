package cmd

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/draftlint"
	"go.kenn.io/msgvault/internal/fielddigest"
	"go.kenn.io/msgvault/internal/opserr"
	"go.kenn.io/msgvault/internal/sourceops"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
)

type messageSendIntent struct {
	StatusOnly           bool
	Reconcile            string
	OperationID, DraftID string
	Revision             int64
	Account              string
	SourceID             int64
	SourceIDSet          bool
	To                   string
	Body                 string
	File                 string
	ReplyTo              int64
	JSON                 bool
}

type messageSendOutput struct {
	OperationID       string              `json:"operation_id"`
	ArchivedMessageID int64               `json:"archived_message_id,omitempty"`
	Status            string              `json:"status"`
	Reason            string              `json:"reason,omitempty"`
	SourceID          int64               `json:"source_id"`
	ChatID            string              `json:"chat_id"`
	PersonUID         string              `json:"person_uid,omitempty"`
	PendingMessageID  string              `json:"pending_message_id,omitempty"`
	ReplyToMessageID  string              `json:"reply_to_message_id,omitempty"`
	FileName          string              `json:"file_name,omitempty"`
	Warnings          []draftlint.Warning `json:"warnings,omitempty"`
}

func invalidMessageSendArgs(format string, args ...any) (messageSendIntent, error) {
	return messageSendIntent{}, draftReplyError("invalid_args", fmt.Errorf(format, args...))
}

func parseMessageSendArgs(args []string) (messageSendIntent, error) {
	if !api.IsCLIRunMessageSend(args) {
		return invalidMessageSendArgs("expected %s as the command", api.CLIRunMessageSendCommand)
	}
	var intent messageSendIntent
	seen := map[string]bool{}
	rest := args[2:]
	for len(rest) > 0 {
		nameValue, ok := strings.CutPrefix(rest[0], "--")
		rest = rest[1:]
		if !ok {
			return invalidMessageSendArgs("message send accepts flags only")
		}
		name, value, hasValue := strings.Cut(nameValue, "=")
		if seen[name] {
			return invalidMessageSendArgs("--%s given more than once", name)
		}
		seen[name] = true
		// Boolean flags never take the next argument as their value.
		switch name {
		case "status-only", "json", "verbose", "log-sql":
			enabled := true
			if hasValue {
				var err error
				if enabled, err = strconv.ParseBool(value); err != nil {
					return invalidMessageSendArgs("--%s accepts one boolean value", name)
				}
			}
			if name == "status-only" {
				intent.StatusOnly = enabled
			}
			if name == "json" {
				intent.JSON = enabled
			}
			continue
		}
		if !hasValue {
			if len(rest) == 0 {
				return invalidMessageSendArgs("--%s requires a value", name)
			}
			value, rest = rest[0], rest[1:]
		}
		switch name {
		case cmdUseAccount:
			intent.Account = strings.TrimSpace(value)
		case "operation-id", "draft-id":
			if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\x00\r\n") {
				return invalidMessageSendArgs("--%s must be a nonblank single-line ID", name)
			}
			if name == "operation-id" {
				intent.OperationID = value
			} else {
				intent.DraftID = value
			}
		case "source-id", "reply-to", "revision":
			id, err := parseSendID(value)
			if err != nil {
				return invalidMessageSendArgs("--%s: %v", name, err)
			}
			if name == "source-id" {
				intent.SourceID, intent.SourceIDSet = id, true
			} else if name == "revision" {
				intent.Revision = id
			} else {
				intent.ReplyTo = id
			}
		case "reconcile":
			if value != "sent" && value != "not-sent" {
				return invalidMessageSendArgs("--reconcile requires sent or not-sent")
			}
			intent.Reconcile = value
		case "to":
			intent.To = strings.TrimSpace(value)
		case "body":
			intent.Body = value
		case "file":
			intent.File = value
		case "log-level", "log-sql-slow-ms":
			// The client forwards root logging flags; the daemon's own logging applies.
		default:
			return invalidMessageSendArgs("unknown flag --%s", name)
		}
	}
	switch {
	case (intent.Account == "") == !intent.SourceIDSet:
		return invalidMessageSendArgs("give exactly one of --account or --source-id")
	case seen["status-only"] || seen["reconcile"]:
		if intent.OperationID == "" || seen["status-only"] && (!intent.StatusOnly || seen["reconcile"]) || seen["draft-id"] || seen["revision"] || seen["to"] || seen["body"] || seen["file"] || seen["reply-to"] {
			return invalidMessageSendArgs("use --operation-id and either --status-only or --reconcile without message arguments")
		}
		return intent, nil
	case seen["draft-id"] || seen["revision"]:
		if intent.OperationID == "" || intent.DraftID == "" || intent.Revision == 0 || seen["to"] || seen["file"] || seen["body"] || seen["reply-to"] {
			return invalidMessageSendArgs("give --draft-id, --revision and --operation-id without content or destination overrides")
		}
		return intent, nil
	case intent.To == "":
		return invalidMessageSendArgs("--to names the archived chat")
	case seen["file"] && intent.File == "":
		return invalidMessageSendArgs("--file must name a file")
	case strings.ContainsRune(intent.Body, 0):
		return invalidMessageSendArgs("--body must be text")
	case strings.TrimSpace(intent.Body) == "" && intent.File == "":
		return invalidMessageSendArgs("give --body, --file, or both")
	}

	return intent, nil
}

func (a *storeAPIAdapter) runCLIMessageSend(ctx context.Context, req api.CLIRunRequest, emit func(api.CLIRunEvent) error) error {
	if req.Grant != nil && !req.Grant.HasPermission(agentgrant.PermissionMessageSend) {
		return draftReplyNotPermitted(errors.New("missing message.send"))
	}
	intent, err := parseMessageSendArgs(req.Args)
	if err != nil {
		return err
	}
	inspect := intent.StatusOnly || intent.Reconcile != ""
	if req.Grant != nil && inspect {
		return draftReplyNotPermitted(errors.New("only owners can inspect or reconcile sends"))
	}
	if req.Grant != nil && intent.File != "" {
		return draftReplyNotPermitted(errors.New("only owners can attach files"))
	}
	if intent.OperationID == "" {
		if req.Grant != nil {
			return draftReplyError("invalid_args", errors.New("missing --operation-id"))
		}
		intent.OperationID = rand.Text()
	}
	source, err := sourceops.ResolveExactOneContext(ctx, a.store, sourceops.Selector{
		Account: intent.Account, SourceID: intent.SourceID, SourceIDSet: intent.SourceIDSet,
	})
	if err != nil {
		code := "invalid_source"
		if opserr.KindOf(err) == opserr.KindInternal {
			code = "provider_unavailable"
		}
		return draftReplyError(code, err)
	}
	// Owners can still recover evidence after disabling new sends.
	if !inspect || source.SourceType != "beeper" {
		if err := authorizeDraftPolicy("beeper", a.beeperDraftPolicy, source.ID, source.SourceType); err != nil {
			return err
		}
	}
	if grant := req.Grant; grant != nil {
		ref := agentgrant.SourceRef{ID: source.ID, Type: source.SourceType, Identifier: source.Identifier}
		granted, ok := grant.MatchingSource(ref)
		if !ok || granted.ID != source.ID || source.Identifier == "" || !slices.Contains(granted.SenderKeys, source.Identifier) {
			return draftReplyNotPermitted(errors.New("Beeper sender is not authorized"))
		}
	}
	execution, err := a.lockBeeperSource(ctx, source.ID)
	if err != nil {
		return err
	}
	defer func() { _ = execution.Release() }()
	output := messageSendOutput{SourceID: source.ID, ChatID: intent.To, OperationID: intent.OperationID}
	op := store.BeeperSend{OperationID: intent.OperationID, SourceID: source.ID, AccountID: source.Identifier, DraftID: intent.DraftID, Revision: intent.Revision}
	var saved string
	var file *os.File
	var digest string
	if inspect {
		saved, err = a.store.InspectBeeperSendContext(ctx, &op)
		if err != nil {
			return sendStorageError(err)
		}
		if saved == "" {
			return draftReplyError("operation_not_found", errors.New("operation not found on this account"))
		}
	} else {
		if intent.File != "" {
			file, digest, err = snapshotSendFile(req.Cwd, intent.File)
			if err != nil {
				return err
			}
			defer func() { _ = file.Close() }()
			output.FileName = filepath.Base(intent.File)
		}

		// A saved revision identifies immutable content. Replay before looking at
		// mutable composer state, including whether the revision has been retired.
		op.PayloadHash = intent.payloadHash(source, output.FileName, digest)
		op.RequestHash = fielddigest.Sum("msgvault.beeper.request.v1", op.PayloadHash, intent.DraftID, strconv.FormatInt(intent.Revision, 10))
		saved, err = a.store.BeeperSendOutcomeContext(ctx, op)
		if err != nil {
			return sendStorageError(err)
		}
	}
	if saved != "" {
		if err = json.Unmarshal([]byte(saved), &output); err != nil {
			return sendStorageError(err)
		}
		if intent.Reconcile != "" {
			if err = a.reconcileBeeperSend(ctx, op, &output, intent.Reconcile); err != nil {
				return err
			}
		}
	} else {
		// Fresh owner sends can have a daemon-generated key. Recover it before
		// contacting Beeper, even when the provider is still unreachable.
		if intent.DraftID == "" {
			unresolved, lookupErr := a.store.UnresolvedBeeperSendContext(ctx, op)
			if lookupErr != nil {
				return sendStorageError(lookupErr)
			}
			if unresolved != "" {
				if req.Grant == nil {
					output.OperationID, output.Status, output.Reason = unresolved, "operation_conflict", "unresolved_send"
					if emitErr := emitMessageSend(emit, cliStreamStderr, intent.JSON, output); emitErr != nil {
						return draftReplyError("output_failed", emitErr)
					}
				}
				return sendStorageError(store.ErrBeeperSendConflict)
			}
		}
		err = a.executeBeeperSend(ctx, source, intent, file, digest, &op, &output)
		if err != nil {
			return err
		}
	}
	stream := cliStreamStdout
	if !inspect && output.Status != "accepted" && output.Status != "confirmed_sent" {
		stream = cliStreamStderr
		err = draftReplyError(output.Status, errors.New(output.Status))
	} else if output.Status == "accepted" {
		// A missing row or unavailable archive lookup cannot undo acceptance.
		output.ArchivedMessageID, _ = a.store.ArchivedBeeperSendContext(ctx, op, output.ChatID, output.PendingMessageID)
	}
	if emitErr := emitMessageSend(emit, stream, intent.JSON, output); emitErr != nil && err == nil {
		return draftReplyError("output_failed", emitErr)
	}
	return err
}

func (a *storeAPIAdapter) reconcileBeeperSend(ctx context.Context, op store.BeeperSend, output *messageSendOutput, decision string) error {
	status := "confirmed_not_sent"
	if decision == "sent" {
		status = "confirmed_sent"
	}
	if output.Status == status {
		return nil
	}
	if output.Status != "remote_unknown" {
		return sendStorageError(store.ErrBeeperSendConflict)
	}
	output.Status, output.Reason = status, "owner_confirmed"
	raw, err := json.Marshal(output)
	if err == nil {
		err = a.store.FinishBeeperSendContext(ctx, op, status, string(raw))
	}
	if err != nil {
		return sendStorageError(err)
	}
	return nil
}

func sendStorageError(err error) error {
	if errors.Is(err, store.ErrBeeperSendConflict) {
		return draftReplyError("operation_conflict", err)
	}
	return draftReplyError("provider_unavailable", err)
}

// Re-anchoring rewrites Beeper reply IDs. Fence the stable archive row
// and preserve the actual wire ID separately in the recorded outcome.
func (intent messageSendIntent) payloadHash(source *store.Source, name, digest string) string {
	return fielddigest.Sum("msgvault.beeper.payload.v1", strconv.FormatInt(source.ID, 10), source.Identifier, intent.To, intent.Body, strconv.FormatInt(intent.ReplyTo, 10), name, digest)
}

// Snapshot before binding the request so the uploaded bytes cannot change.
func snapshotSendFile(cwd, path string) (*os.File, string, error) {
	src, err := openMessageSendFile(cwd, path)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = src.Close() }()
	f, err := os.CreateTemp("", "msgvault-send-*")
	if err != nil {
		return nil, "", sendStorageError(err)
	}
	if err = os.Remove(f.Name()); err != nil {
		_ = f.Close()
		return nil, "", sendStorageError(err)
	}
	h := sha256.New()
	if _, err = io.Copy(io.MultiWriter(f, h), src); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, "", sendStorageError(err)
	}
	return f, fmt.Sprintf("%x", h.Sum(nil)), nil
}

func (a *storeAPIAdapter) executeBeeperSend(ctx context.Context, source *store.Source, intent messageSendIntent, file *os.File, digest string, op *store.BeeperSend, output *messageSendOutput) error {
	params, client, err := a.prepareBeeperSend(ctx, source, &intent, file, output)
	if intent.DraftID != "" {
		op.PayloadHash = intent.payloadHash(source, output.FileName, digest)
	}
	claimed := false
	var claimErr error
	if err == nil {
		err = a.store.WithChatDeliveryAdmissionContext(ctx, source.ID, intent.To, func(ctx context.Context) error {
			output.Status = "remote_unknown"
			raw, e := json.Marshal(output)
			if e == nil {
				e = a.store.RecordBeeperSendContext(ctx, *op, output.Status, string(raw))
			}
			if e != nil {
				claimErr = e
				return e
			}
			claimed = true
			receipt, e := client.SendMessage(ctx, intent.To, params)
			if e != nil {
				return draftReplyError(beeperSendFailureCode(e, true), e)
			}
			if receipt.ChatID != intent.To {
				return draftReplyError("remote_unknown", errors.New("unexpected receipt chat"))
			}
			output.PendingMessageID = receipt.PendingMessageID
			return nil
		})
	}
	if claimErr != nil {
		return sendStorageError(claimErr)
	}
	admission, _ := errors.AsType[*store.DeliveryAdmissionError](err)
	if admission != nil && len(admission.Policies) == 1 {
		output.PersonUID = admission.Policies[0].PersonUID
	}
	switch {
	case err == nil:
		output.Status = "accepted"
	case admission != nil && !admission.ProviderAttempted:
		output.Status, output.Reason = admission.Code, admission.Reason
	default:
		output.Status = "provider_unavailable"
		if coded, ok := errors.AsType[*api.CLIRunCodedError](err); ok {
			output.Status = coded.Code
		}
	}
	evidence, cancel := localDraftEvidenceContext(ctx)
	defer cancel()
	raw, err := json.Marshal(output)
	if err == nil {
		if claimed {
			err = a.store.FinishBeeperSendContext(evidence, *op, output.Status, string(raw))
		} else {
			err = a.store.RecordBeeperSendContext(evidence, *op, output.Status, string(raw))
		}
	}
	if err != nil {
		if !claimed {
			return sendStorageError(err)
		}
		output.Status = "remote_unknown"
		output.PendingMessageID = ""
	}
	return nil
}

func (a *storeAPIAdapter) prepareBeeperSend(ctx context.Context, source *store.Source, intent *messageSendIntent, file *os.File, output *messageSendOutput) (beeper.SendParams, *beeper.Client, error) {
	var params beeper.SendParams
	if intent.DraftID != "" {
		draft, err := a.store.GetBeeperDraftContext(ctx, intent.DraftID)
		if err != nil && !errors.Is(err, store.ErrBeeperDraftNotFound) {
			return params, nil, sendStorageError(err)
		}
		if err != nil || draft.SourceID != source.ID || draft.DiscardedAt != nil || draft.Pending != nil || draft.Revision != intent.Revision || draft.Text == nil {
			return params, nil, draftReplyError("revision_mismatch", store.ErrBeeperDraftRevision)
		}
		intent.To, intent.Body = draft.ChatID, *draft.Text
		output.ChatID = intent.To
		if err = validBeeperDraftBody(intent.Body); err != nil {
			return params, nil, err
		}
	}
	chats, err := a.store.ConversationMetadataBatchContext(ctx, source.ID, []string{intent.To})
	if err != nil {
		return params, nil, draftReplyError("provider_unavailable", err)
	}
	if _, ok := chats[intent.To]; !ok {
		return params, nil, draftReplyError("chat_not_found", errors.New("chat is not archived under the selected source"))
	}
	if intent.Body != "" {
		lint := draftlint.Check(draftlint.Input{Kind: "compose", Channel: "chat", Body: intent.Body})
		output.Warnings = lint.Warnings
		if lint.Blocking() {
			return params, nil, draftReplyError("draft_lint_failed", errors.New("message text contains draft lint errors"))
		}
	}
	var replyTo *store.APIMessage
	if intent.ReplyTo != 0 {
		replyTo, err = a.store.GetMessageContext(ctx, intent.ReplyTo)
		if err != nil && !errors.Is(err, store.ErrMessageNotFound) {
			return params, nil, draftReplyError("provider_unavailable", err)
		}
		if err != nil || replyTo.SourceID != source.ID || replyTo.SourceConversationID != intent.To {
			return params, nil, draftReplyError("invalid_reply_target", errors.New("--reply-to must name an archived message in this chat"))
		}
		output.ReplyToMessageID = replyTo.SourceMessageID
	}
	client, err := a.beeperDraftClient()
	if err != nil {
		return params, nil, err
	}

	if err = a.store.WithChatDeliveryAdmissionContext(ctx, source.ID, intent.To, func(context.Context) error { return nil }); err != nil {
		return params, nil, err
	}
	params.Text, params.ReplyToMessageID = intent.Body, output.ReplyToMessageID
	if file != nil {
		if err = verifyBeeperSend(ctx, client, source, *intent, replyTo, output); err != nil {
			return params, nil, err
		}
		if params.UploadID, err = client.UploadAsset(ctx, file, output.FileName); err != nil {
			return params, nil, draftReplyError(beeperSendFailureCode(err, false), err)
		}
	}
	return params, client, verifyBeeperSend(ctx, client, source, *intent, replyTo, output)
}

// openMessageSendFile opens the one attachment on the daemon host. A relative
// path needs the caller's working directory, which only the local daemon has.
func openMessageSendFile(cwd, path string) (*os.File, error) {
	if !filepath.IsAbs(path) {
		if cwd == "" {
			return nil, draftReplyError("invalid_args", errors.New("--file must be an absolute path without a working directory"))
		}
		path = filepath.Join(cwd, path)
	}
	file, err := os.Open(path) // #nosec G304 -- owner-only command names a file on its own host.
	if err != nil {
		return nil, draftReplyError("invalid_args", err)
	}
	info, err := file.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = errors.New("--file must name a regular file")
	}
	if err != nil {
		_ = file.Close()
		return nil, draftReplyError("invalid_args", err)
	}
	return file, nil
}

func verifyBeeperSend(ctx context.Context, client *beeper.Client, source *store.Source, intent messageSendIntent, replyTo *store.APIMessage, output *messageSendOutput) error {
	if replyTo != nil {
		if err := client.VerifyArchivedMessage(ctx, intent.To, replyTo.SourceMessageID, replyTo.SentAt); err != nil {
			code := "provider_unavailable"
			if errors.Is(err, beeper.ErrNotFound) || errors.Is(err, beeper.ErrArchivedMessageMismatch) {
				code = "invalid_reply_target"
			}
			return draftReplyError(code, err)
		}
	}
	chat, err := client.GetChat(ctx, intent.To)
	switch {
	case errors.Is(err, beeper.ErrNotFound):
		return draftReplyError("chat_not_found", err)
	case err != nil:
		return draftReplyError("provider_unavailable", err)
	case chat.ID != intent.To || chat.AccountID != source.Identifier:
		return draftReplyError("provider_identity_mismatch", errors.New("beeper returned another chat"))
	case chat.Merge != nil:
		return draftReplyError("not_supported", errors.New("send to a member chat, not a merged chat"))
	case !chat.IsDirect():
		// Archived route proof can be days old; a chat that has since become
		// a group would reach recipients the delivery policy never admitted.
		output.Reason = "chat_not_direct"
		return draftReplyError("draft_required", errors.New("beeper no longer reports a direct chat"))
	}
	state, err := chat.DraftState()
	if err != nil {
		return draftReplyError("not_supported", err)
	}
	var expected *string
	if intent.DraftID != "" {
		expected = &intent.Body
	}
	if !beeperDraftMatches(state, expected) {
		return draftReplyError("composer_changed", errors.New("unexpected Beeper composer content"))
	}
	return nil
}

// beeperSendFailureCode classifies a failed write. A 3xx or 4xx answer is a
// rejection; any other failure of the final post may still have sent.
func beeperSendFailureCode(err error, posting bool) string {
	if writeErr, ok := errors.AsType[*beeper.WriteError](err); ok {
		if writeErr.Status >= 300 && writeErr.Status < 500 {
			return "provider_rejected"
		}
		if posting {
			return "remote_unknown"
		}
	}
	return "provider_unavailable"
}

func emitMessageSend(emit func(api.CLIRunEvent) error, stream string, asJSON bool, output messageSendOutput) error {
	if emit == nil {
		return nil
	}
	if asJSON {
		data, err := json.Marshal(output)
		if err != nil {
			return err
		}
		return emit(api.CLIRunEvent{Type: stream, Data: string(data) + "\n"})
	}
	var b strings.Builder
	fmt.Fprintf(&b, "status: %s\n", textutil.SanitizeTerminal(output.Status))
	fmt.Fprintf(&b, "operation: %s\n", textutil.SanitizeTerminal(output.OperationID))
	if output.ArchivedMessageID != 0 {
		fmt.Fprintf(&b, "archived message: %d\n", output.ArchivedMessageID)
	}
	if output.Reason != "" {
		fmt.Fprintf(&b, "reason: %s\n", textutil.SanitizeTerminal(output.Reason))
	}
	fmt.Fprintf(&b, "beeper chat: %s\n", textutil.SanitizeTerminal(output.ChatID))
	if output.PersonUID != "" {
		fmt.Fprintf(&b, "person: %s\n", textutil.SanitizeTerminal(output.PersonUID))
	}
	if output.PendingMessageID != "" {
		fmt.Fprintf(&b, "pending message: %s\n", textutil.SanitizeTerminal(output.PendingMessageID))
	}
	if output.FileName != "" {
		fmt.Fprintf(&b, "file: %s\n", textutil.SanitizeTerminal(output.FileName))
	}
	if output.Reason == "unresolved_send" {
		b.WriteString("Use --status-only with the operation ID above to inspect the earlier send.\n")
	}
	if output.Status == "remote_unknown" {
		b.WriteString("Beeper may have sent this message. Read the chat before sending again.\n")
	}
	return emit(api.CLIRunEvent{Type: stream, Data: b.String() + draftLintText(draftlint.Result{Warnings: output.Warnings})})
}
