package mcp

import (
	"context"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/identifiers"
)

// IdentifierBackend is available only on unrestricted owner connections.
type IdentifierBackend interface {
	IdentifierHistoryContext(ctx context.Context, messageID, personID int64, kind string) (identifiers.History, error)
	ReviewIdentifierContext(ctx context.Context, messageID int64, evidence, decision string) error
	BackfillIdentifiersContext(ctx context.Context) (bool, error)
}

type identifierReceipt struct {
	Status string `json:"status"`
}

// Report an MCP tool failure without exposing backend errors or archive data.
func identifierToolFailure(message string) (*toolResult, error) {
	return toolErrorResult(message), nil
}

func identifierDefinitions() []toolDefinition {
	return []toolDefinition{
		readDefinition(ToolIdentifierHistory, "Inspect untrusted payment and contact claims from one sender. Supply message_id, or person_id and kind. Incomplete means historical indexing has not finished.", closedObject(map[string]*jsonschema.Schema{
			toolArgMessageID: safeIDSchema("Archived sender message"), toolArgPersonID: safeIDSchema("Linked person"), "kind": stringSchema("Identifier kind", identifiers.Kinds()...),
		}), outputSchemaFor[identifiers.History](), (*handlers).identifierHistory),
		destructiveWriteDefinition(ToolReviewIdentifier, "Confirm a change as known or dismiss only this occurrence. Requires client confirmation.", closedObject(map[string]*jsonschema.Schema{
			toolArgMessageID: safeIDSchema("Message reporting the change"), "evidence": stringSchema("Evidence token from the pending change"), "decision": stringSchema("Review decision", "acknowledge", "dismiss"),
		}, toolArgMessageID, "evidence", "decision"), outputSchemaFor[identifierReceipt](), (*handlers).reviewIdentifier),
		destructiveWriteDefinition(ToolBackfillIdentifiers, "Index all remaining historical messages locally in resumable batches. Requires client confirmation.", closedObject(map[string]*jsonschema.Schema{}), outputSchemaFor[identifierReceipt](), (*handlers).backfillIdentifiers),
	}
}

func (h *handlers) identifierHistory(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	_, byMessage := args[toolArgMessageID]
	_, byPerson := args[toolArgPersonID]
	kind := stringArgument(args, "kind")
	if byMessage == byPerson || byPerson && kind == "" {
		return toolErrorResult("Supply one message_id or a person_id with kind"), nil
	}
	key := toolArgMessageID
	if byPerson {
		key = toolArgPersonID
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
		return identifierToolFailure("Cannot load identifier history")
	}
	return jsonResult(history)
}

// Never interpolate free-form mailbox or URL text into an approval prompt.
func identifierSuffix(c identifiers.Claim) string {
	switch c.Kind {
	case "account", "iban", "bic", "routing", "sort_code", "phone":
		n := min(4, len(c.Value)/2)
		if n > 0 {
			return " ending " + c.Value[len(c.Value)-n:]
		}
	}
	return ""
}

func (h *handlers) reviewIdentifier(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	id, err := getIDArg(args, toolArgMessageID)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	decision, evidence := stringArgument(args, "decision"), stringArgument(args, "evidence")
	history, err := h.identifiers.IdentifierHistoryContext(ctx, id, 0, "")
	if err != nil {
		return identifierToolFailure("Cannot load identifier history")
	}
	for _, c := range history.Pending {
		if c.MessageID != id || c.Evidence != evidence {
			continue
		}
		prompt := fmt.Sprintf("Approve %s for the pending %s%s on message %d (evidence %.12s)?", decision, c.Kind, identifierSuffix(c.Claim), id, c.Evidence)
		if err := req.confirmUserAction(ctx, prompt); err != nil {
			return confirmationToolError(err)
		}
		if err := h.identifiers.ReviewIdentifierContext(ctx, id, evidence, decision); err != nil {
			return identifierToolFailure("Review failed. Refresh identifier history before retrying.")
		}
		return jsonResult(identifierReceipt{Status: "ok"})
	}
	return toolErrorResult("Change is no longer pending"), nil
}

func (h *handlers) backfillIdentifiers(ctx context.Context, req toolRequest) (*toolResult, error) {
	if err := req.confirmUserAction(ctx, "Index all remaining archived messages for identifier changes locally? Completed batches are saved if you cancel."); err != nil {
		return confirmationToolError(err)
	}
	if err := h.indexIdentifierPages(ctx, req.reportProgress); err != nil {
		return identifierToolFailure("Historical indexing stopped. Run backfill_identifiers again to resume from the last committed batch.")
	}
	return jsonResult(identifierReceipt{Status: "ok"})
}

func (h *handlers) indexIdentifierPages(ctx context.Context, report func(float64, string) error) error {
	for page := 1; ; page++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := h.identifiers.BackfillIdentifiersContext(ctx)
		if err != nil || !more {
			return err
		}
		if report != nil {
			if err := report(float64(page), "Indexed a batch of archived messages"); err != nil {
				return err
			}
		}
	}
}
