package mcp

import (
	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/pkg/client/generated"
)

type SlackSyncPolicy struct {
	ETag           string              `json:"etag"`
	PendingRestart bool                `json:"pending_restart"`
	Settings       []generated.Setting `json:"settings"`
}

type PersonEditContext struct {
	ETag   string           `json:"etag"`
	Person generated.Person `json:"person"`
}

// The generated Settings value uses a private JSON union whose fields are not
// visible to reflection. Declare its real wire variants for MCP validation.
func slackPolicyOutputSchema() *jsonschema.Schema {
	schema := outputSchemaFor[SlackSyncPolicy]()
	schema.Properties["settings"].Items.Properties["value"] = &jsonschema.Schema{OneOf: []*jsonschema.Schema{
		closedObject(map[string]*jsonschema.Schema{"boolean": booleanSchema("Selected boolean value")}, "boolean"),
		closedObject(map[string]*jsonschema.Schema{"strings": {Type: schemaTypeArray, Items: stringSchema("Selected channel")}}, "strings"),
	}}
	return schema
}

type AwaitMessageResult struct {
	Status           string                        `json:"status"`
	Cursor           string                        `json:"cursor"`
	Message          *generated.ChangedMessageJSON `json:"message,omitempty"`
	NotLiveSourceIDs []int64                       `json:"not_live_source_ids"`
}

// Keep tools/list small while returning the same masked row as list_changes.
func awaitMessageOutputSchema() *jsonschema.Schema {
	const objectType = "object"
	const integerType = "integer"
	return closedObject(map[string]*jsonschema.Schema{
		"status":              stringSchema("", "message", "timeout", "not_live"),
		"cursor":              stringSchema(""),
		"message":             {Type: objectType, Description: "list_changes row with normal masking"},
		"not_live_source_ids": {Type: schemaTypeArray, Items: &jsonschema.Schema{Type: integerType}},
	}, "status", "cursor", "not_live_source_ids")
}

func sourceOperationalDefinitions() []operationalDefinition {
	return []operationalDefinition{
		newOperationalDefinition(ToolAwaitMessage, "Wait for the first matching arrival. Resume with the returned cursor and unchanged filters. Imports and backfills count as arrivals.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{
			"conversation_ids":    {Type: schemaTypeArray, Items: safeIDSchema("Conversation ID")},
			"source_ids":          {Type: schemaTypeArray, Items: safeIDSchema("Source ID")},
			toolArgPersonID:       safeIDSchema("Durable person ID of the sender"),
			"sender":              stringSchema("Sender address or handle"),
			"reply_to_message_id": safeIDSchema("Explicit reply to this archived message"),
			"incoming_only":       booleanSchema("Only messages received from others"),
			"cursor":              stringSchema("Cursor from await_message. Omit to start now"),
			"timeout_seconds":     boundedIntegerSchema("Maximum wait in seconds (default 30)", 1, 60),
		}), awaitMessageOutputSchema(), false),
		newOperationalDefinition(ToolListChanges, "Page through message changes. Empty pages can have has_more=true. Keep filters fixed.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{
			"start":            stringSchema("Default beginning. now returns only a safe cursor. Omit on resume.", "beginning", "now"),
			"cursor":           stringSchema("Previous cursor"),
			toolArgLimit:       boundedIntegerSchema("Maximum matching messages", 1, 500),
			"person_id":        safeIDSchema("Durable person ID"),
			"source_ids":       {Type: schemaTypeArray, Items: safeIDSchema("Source ID")},
			"conversation_ids": {Type: schemaTypeArray, Items: safeIDSchema("Conversation ID")},
			"incoming_only":    booleanSchema("Best-effort incoming filter; direction corrections alone do not redeliver changes"),
		}), outputSchemaFor[generated.ChangesResponse](), false),
		newOperationalDefinition("list_source_status", "Read source synchronization capabilities, latest runs, and queued or pending scheduler work.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{"source_type": stringSchema("Optional exact source type")}), outputSchemaFor[generated.SourceStatusResponse](), false),
		newOperationalDefinition("get_source_identities", "Read confirmed sender identities and confirmation signals for one source.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{"source_id": safeIDSchema("Exact archived source ID")}, "source_id"), outputSchemaFor[generated.SourceIdentitiesResponse](), false),
		newOperationalDefinition("get_slack_sync_policy", "Read Slack channel and direct-message selection, exact settings ETag and restart state. No credentials or unrelated settings are returned.", OperationFamilySources, closedObject(nil), slackPolicyOutputSchema(), false),
		newOperationalDefinition("update_slack_sync_policy", "Change Slack channel and direct-message selection using the exact ETag. Omitted fields are preserved; false and empty arrays are explicit changes. Requires approval and may require daemon restart.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{
			"etag":             stringSchema("Exact ETag from get_slack_sync_policy"),
			"dms":              booleanSchema("Include one-to-one direct messages"),
			"group_dms":        booleanSchema("Include group direct messages"),
			"channels":         {Type: schemaTypeArray, Items: stringSchema("Exact channel selector")},
			"exclude_channels": {Type: schemaTypeArray, Items: stringSchema("Exact excluded channel selector")},
		}, "etag"), slackPolicyOutputSchema(), true),
		newOperationalDefinition("get_participant_identity", "Read an observed participant's identifiers, service and scope context, cluster members and link-origin evidence.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{"participant_id": safeIDSchema("Observed participant ID")}, "participant_id"), outputSchemaFor[generated.PersonSummary](), false),
		newOperationalDefinition("get_cache_build_status", "Observe one accepted analytics cache build job. Unknown, restarted or evicted jobs return a refusal; this call does not start or repair a build.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{"job_id": stringSchema("Opaque job ID from a fresh query response")}, "job_id"), outputSchemaFor[generated.CacheBuildStatus](), false),
		newOperationalDefinition("get_person_edit_context", "Read a durable person's identity, saved display name, revision and exact ETag for editing.", OperationFamilyRecords, closedObject(map[string]*jsonschema.Schema{"person_id": safeIDSchema("Durable person ID")}, "person_id"), outputSchemaFor[PersonEditContext](), false),
		newOperationalDefinition("set_person_display_name", "Set a durable person's display name using the exact ETag. An explicit empty string clears the saved name. Requires approval.", OperationFamilyRecords, closedObject(map[string]*jsonschema.Schema{
			"person_id": safeIDSchema("Durable person ID"), "etag": stringSchema("Exact ETag from get_person_edit_context"), "display_name": stringSchema("Saved name; empty clears it"),
		}, "person_id", "etag", "display_name"), outputSchemaFor[PersonEditContext](), true),
		newOperationalDefinition("get_source_scheduler_status", "Read source scheduler status, including queued and pending work. This does not start synchronization.", OperationFamilySources, closedObject(nil), outputSchemaFor[generated.SchedulerStatusResponse](), false),
		newOperationalDefinition("sync_source", "Request synchronization using the configured source scheduler. Generic sources run their configured shared source job; acceptance is not completion. Requires explicit approval.", OperationFamilySources, closedObject(map[string]*jsonschema.Schema{
			"account":     stringSchema("Exact configured source identifier from list_source_status"),
			"source_type": stringSchema("Exact source type; required for generic source jobs"),
		}, "account", "source_type"), outputSchemaFor[generated.TriggerSyncResponse](), true),
	}
}
