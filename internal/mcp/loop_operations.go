package mcp

import (
	"encoding/json/jsontext"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func loopOperationalDefinitions() []operationalDefinition {
	return []operationalDefinition{
		newOperationalDefinition("list_open_loops", "List unanswered reply_owed and awaiting_reply questions, oldest first. coverage_incomplete means repeat the same call to continue checking retained evidence; next_cursor means more remain, so pass it as cursor with the same filters; skipped_unparseable means an unreadable original may contain a reply that settled a listed loop. These evidence warnings do not measure source freshness.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			"kind":       stringSchema("Only reply_owed (waiting on the owner) or awaiting_reply (waiting on the other person)", "reply_owed", "awaiting_reply"),
			"channel":    stringSchema("Only questions on this channel: email or chat", "email", "chat"),
			"older_than": stringSchema("Only questions waiting at least this long, such as 7d, 2w, 1m, or 1y"),
			"source":     stringSchema("Only questions from this account or source ID"),
			"collection": stringSchema("Collection name from list_message_collections; mutually exclusive with source"),
			"cursor":     stringSchema("next_cursor from the previous page, sent with the same filters"),
			"person_id":  safeIDSchema("Only questions with this durable person ID"),
			"limit":      {Type: "integer", Minimum: new(float64(1)), Maximum: new(float64(200)), Default: jsontext.Value("50")},
		}), outputSchemaFor[generated.LoopListResponse](), false),
		newOperationalDefinition("close_open_loop", "Mark done exactly the listed questions after rechecking the anchor's evidence. Questions that appeared after the list stay open. Requires approval.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			"message_id":           safeIDSchema("Exact anchor_message_id from a list or decision receipt"),
			"question_message_ids": listedQuestionsSchema(),
		}, "message_id", "question_message_ids"), outputSchemaFor[generated.LoopDecisionResponse](), true),
		newOperationalDefinition("snooze_open_loop", "Snooze exactly the listed questions after rechecking the anchor's evidence. Questions that appeared after the list stay open. Requires approval. until accepts RFC3339 or YYYY-MM-DD at the start of the local date; relative durations are rejected.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			"message_id":           safeIDSchema("Exact anchor_message_id from a list or decision receipt"),
			"question_message_ids": listedQuestionsSchema(),
			"until":                stringSchema("Future RFC3339 instant or YYYY-MM-DD at the start of the local date"),
		}, "message_id", "question_message_ids", "until"), outputSchemaFor[generated.LoopDecisionResponse](), true),
		newOperationalDefinition("reopen_open_loop", "Clear the saved decision on one exact question. Use its anchor_message_id from a previous list or decision receipt because hidden questions are absent from the current list. Requires approval.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{"message_id": safeIDSchema("Exact anchor_message_id from a previous list or decision receipt")}, "message_id"), outputSchemaFor[generated.LoopDecisionResponse](), true),
	}
}

func listedQuestionsSchema() *jsonschema.Schema {
	one := 1
	return &jsonschema.Schema{Type: schemaTypeArray, Description: "question_message_ids from the same list item", Items: safeIDSchema("Question message ID"), MinItems: &one}
}
