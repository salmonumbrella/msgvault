package mcp

import (
	"context"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/identifiers"
)

// IdentifierBackend is available only on unrestricted owner connections.
type IdentifierBackend interface {
	IdentifierHistoryContext(context.Context, int64, int64, string) (identifiers.History, error)
	ReviewIdentifierContext(context.Context, int64, string, string) error
	BackfillIdentifiersContext(context.Context) (bool, error)
}

type identifierReceipt struct {
	Status string `json:"status"`
	More   bool   `json:"more"`
}

func identifierDefinitions() []toolDefinition {
	return []toolDefinition{
		readDefinition(ToolIdentifierHistory, "Inspect untrusted payment and contact claims from one sender. Supply message_id, or person_id and kind. Incomplete means historical indexing has not finished.", closedObject(map[string]*jsonschema.Schema{
			"message_id": safeIDSchema("Archived sender message"), "person_id": safeIDSchema("Linked person"), "kind": stringSchema("Identifier kind", "account", "iban", "bic", "routing", "sort_code", "phone", "payment_link", "reply_to", "reply_address", "domain"),
		}), outputSchemaFor[identifiers.History](), (*handlers).identifierHistory),
		destructiveWriteDefinition(ToolReviewIdentifier, "Confirm a change as known or dismiss only this occurrence. Requires client confirmation.", closedObject(map[string]*jsonschema.Schema{
			"message_id": safeIDSchema("Message reporting the change"), "evidence": stringSchema("Evidence token from the pending change"), "decision": stringSchema("Review decision", "acknowledge", "dismiss"),
		}, "message_id", "evidence", "decision"), outputSchemaFor[identifierReceipt](), (*handlers).reviewIdentifier),
		destructiveWriteDefinition(ToolBackfillIdentifiers, "Index up to 100 historical messages locally. Repeat while more is true. Requires client confirmation.", closedObject(map[string]*jsonschema.Schema{}), outputSchemaFor[identifierReceipt](), (*handlers).backfillIdentifiers),
	}
}

func (h *handlers) identifierHistory(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	_, byMessage := args["message_id"]
	_, byPerson := args["person_id"]
	kind := stringArgument(args, "kind")
	if byMessage == byPerson || byPerson && kind == "" {
		return toolErrorResult("Supply one message_id or a person_id with kind"), nil
	}
	key := "message_id"
	if byPerson {
		key = "person_id"
	}
	id, err := getIDArg(args, key)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	var message, person int64
	if byMessage {
		message = id
	} else {
		person = id
	}
	history, err := h.identifiers.IdentifierHistoryContext(ctx, message, person, kind)
	if err != nil {
		return toolErrorResult("Cannot load identifier history"), nil
	}
	return jsonResult(history)
}

func (h *handlers) reviewIdentifier(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	id, err := getIDArg(args, "message_id")
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	decision, evidence := stringArgument(args, "decision"), stringArgument(args, "evidence")
	history, err := h.identifiers.IdentifierHistoryContext(ctx, id, 0, "")
	if err != nil {
		return toolErrorResult("Cannot load identifier history"), nil
	}
	for _, c := range history.Pending {
		if c.MessageID != id || c.Evidence != evidence {
			continue
		}
		if err := req.confirmUserAction(ctx, fmt.Sprintf("Approve %s for the pending %s change on message %d?", decision, c.Kind, id)); err != nil {
			return confirmationToolError(err)
		}
		if err := h.identifiers.ReviewIdentifierContext(ctx, id, evidence, decision); err != nil {
			return toolErrorResult("Review failed. Refresh identifier history before retrying."), nil
		}
		return jsonResult(identifierReceipt{Status: "ok"})
	}
	return toolErrorResult("Change is no longer pending"), nil
}

func (h *handlers) backfillIdentifiers(ctx context.Context, req toolRequest) (*toolResult, error) {
	if err := req.confirmUserAction(ctx, "Index the next 100 archived messages for identifier changes locally?"); err != nil {
		return confirmationToolError(err)
	}
	more, err := h.identifiers.BackfillIdentifiersContext(ctx)
	if err != nil {
		return toolErrorResult("Historical indexing failed"), nil
	}
	return jsonResult(identifierReceipt{Status: "ok", More: more})
}
