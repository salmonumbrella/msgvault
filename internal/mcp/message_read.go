package mcp

import (
	"context"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/emailtags"
)

const ToolMarkMessageRead = "mark_message_read"

func messageReadDefinition() toolDefinition {
	result, failure := outputSchemaFor[emailtags.ReadResult](), outputSchemaFor[emailtags.MessageTagError]()
	definition := writeDefinition(ToolMarkMessageRead, "Mark an opted-in plain Beeper chat read through message_id, or unread with read=false. Reading may send a receipt and cannot be undone. Requires source-wide access.", closedObject(map[string]*jsonschema.Schema{
		"all":            booleanSchema("Mark the entire chat read, including newer messages"),
		toolArgMessageID: safeIDSchema("Archived message ID"), "read": booleanSchema("Desired read state"), "dry_run": booleanSchema("Preview without writing"),
	}, toolArgMessageID, "read"), successOrFailureOutputSchema(result, failure), (*handlers).markMessageRead)
	definition.availability = func(c catalogCapabilities) bool { return c.messageArchive }
	yes := true
	definition.annotations.OpenWorldHint = &yes
	definition.annotations.IdempotentHint = true
	return definition
}

func (h *handlers) markMessageRead(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	id, err := getIDArg(args, toolArgMessageID)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	read, ok := args["read"].(bool)
	if !ok {
		return toolErrorResult("read must be true or false"), nil
	}
	dryRun, _ := args["dry_run"].(bool)
	all, _ := args["all"].(bool)
	if all && !read {
		return toolErrorResult("all requires read=true"), nil
	}
	value, err := h.messageArchive.MarkMessageRead(ctx, id, emailtags.ReadChange{Read: &read, DryRun: dryRun, All: all})
	if err != nil {
		return messageTagErrorResult(err)
	}
	return jsonResult(value)
}
