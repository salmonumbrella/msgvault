package mcp

import (
	"encoding/json/jsontext"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func loopOperationalDefinitions() []operationalDefinition {
	return []operationalDefinition{
		newOperationalDefinition("list_open_loops", "List unanswered reply_owed and awaiting_reply questions. coverage_incomplete means call again to continue checking retained evidence; truncated means narrow by person_id because there is no cursor; skipped_unparseable means an unreadable original may contain a reply that settled a listed loop. These evidence warnings do not measure source freshness.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			"person_id": safeIDSchema("Only questions with this durable person ID"),
			"limit":     {Type: "integer", Minimum: new(float64(1)), Maximum: new(float64(200)), Default: jsontext.Value("50")},
		}), outputSchemaFor[generated.LoopListResponse](), false),
		newOperationalDefinition("close_open_loop", "Mark done exactly the listed questions after rechecking the anchor's evidence. Questions that appeared after the list stay open. Requires approval.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			toolArgMessageID:       safeIDSchema("Exact anchor_message_id from a list or decision receipt"),
			"question_message_ids": listedQuestionsSchema(),
		}, toolArgMessageID, "question_message_ids"), outputSchemaFor[generated.LoopDecisionResponse](), true),
		newOperationalDefinition("snooze_open_loop", "Snooze exactly the listed questions after rechecking the anchor's evidence. Questions that appeared after the list stay open. Requires approval. until accepts RFC3339 or YYYY-MM-DD at the start of the local date; relative durations are rejected.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			toolArgMessageID:       safeIDSchema("Exact anchor_message_id from a list or decision receipt"),
			"question_message_ids": listedQuestionsSchema(),
			"until":                stringSchema("Future RFC3339 instant or YYYY-MM-DD at the start of the local date"),
		}, toolArgMessageID, "question_message_ids", "until"), outputSchemaFor[generated.LoopDecisionResponse](), true),
		newOperationalDefinition("reopen_open_loop", "Clear the saved decision on one exact question. Use its anchor_message_id from a previous list or decision receipt because hidden questions are absent from the current list. Requires approval.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{toolArgMessageID: safeIDSchema("Exact anchor_message_id from a previous list or decision receipt")}, toolArgMessageID), outputSchemaFor[generated.LoopDecisionResponse](), true),
		newOperationalDefinition("list_muted_loops", "List the conversations and senders muted in open loops, with the scope and id that unmute_open_loop takes.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{}), outputSchemaFor[generated.LoopMutesResponse](), false),
		newOperationalDefinition("mute_open_loop", "Hide a listed loop's conversation, or the person it is with at every address saved on them, from open loops. New questions stay hidden too until it is unmuted. Requires approval.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			toolArgMessageID: safeIDSchema("Exact anchor_message_id from list_open_loops"),
			"scope":          stringSchema("What to mute: the loop's conversation, or the sender it is with", "conversation", "sender"),
		}, toolArgMessageID, "scope"), outputSchemaFor[generated.LoopMuteTarget](), true),
		newOperationalDefinition("unmute_open_loop", "Remove one mute. Unanswered questions list again unless another mute hides them; done and snooze decisions stay. Requires approval.", OperationFamilyLoops, closedObject(map[string]*jsonschema.Schema{
			"id":    safeIDSchema("Exact id from list_muted_loops"),
			"scope": stringSchema("The scope listed with that id", "conversation", "sender"),
		}, "id", "scope"), outputSchemaFor[generated.LoopMuteTarget](), true),
	}
}

func listedQuestionsSchema() *jsonschema.Schema {
	one := 1
	return &jsonschema.Schema{Type: schemaTypeArray, Description: "question_message_ids from the same list item", Items: safeIDSchema("Question message ID"), MinItems: &one}
}
