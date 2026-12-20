package mcp

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/emailtags"
)

const ToolListProviderActions = "list_provider_actions"

type ProviderActionBackend interface {
	ListProviderActions(ctx context.Context, q emailtags.ActionQuery) (*emailtags.ActionList, error)
}

func actionKeyArg(args map[string]any) (string, error) {
	value, present := args["action_key"]
	if !present {
		return "", nil
	}
	key, _ := value.(string)
	return key, emailtags.ValidateActionKey(key)
}

func actionKeySchema() *jsonschema.Schema {
	schema := stringSchema("Stable key for one step (1–128 bytes). Reuse after uncertainty to check before retrying. Choose a new key for a new intent.")
	schema.MinLength = new(1)
	return schema
}

func providerActionsDefinition() toolDefinition {
	d := readDefinition(ToolListProviderActions, "List stored tag and archive receipts without contacting providers. Select a message, key or failed=true. Delegates require a message and see their own archive steps.", closedObject(map[string]*jsonschema.Schema{
		toolArgMessageID: safeIDSchema("Archived message or a message in the Beeper chat"),
		"action_key":     actionKeySchema(),
		"failed":         booleanSchema("Only failed steps"),
		toolArgLimit:     boundedIntegerSchema("Page size", 1, 100),
		"offset":         boundedIntegerSchema("Rows to skip", 0, 1000000),
	}), outputSchemaFor[emailtags.ActionList](), (*handlers).listProviderActions)
	d.availability = func(c catalogCapabilities) bool { return c.providerActions }
	return d
}

func (h *handlers) listProviderActions(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	q := emailtags.ActionQuery{Limit: intArg(args, toolArgLimit, 50), Offset: intArg(args, "offset", 0)}
	var err error
	q.Key, err = actionKeyArg(args)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	q.Failed, _ = args["failed"].(bool)
	if _, present := args[toolArgMessageID]; present {
		id, err := getIDArg(args, toolArgMessageID)
		if err != nil {
			return toolErrorResult(err.Error()), nil
		}
		q.MessageID = id
	}
	list, err := h.providerActions.ListProviderActions(ctx, q)
	if err != nil {
		return messageTagErrorResult(err)
	}
	return jsonResult(list)
}
