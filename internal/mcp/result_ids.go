package mcp

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/jsonexact"
	"go.kenn.io/msgvault/internal/personcard"
	"go.kenn.io/msgvault/internal/store"
)

// Only traverse declared entity paths. The same field names occur in SQL
// projections, provider data, arbitrary attributes and echoed filters.
type idPaths map[idKind]string

var messagePage = idPaths{messageID: "data.id", conversationID: "data.conversation_id"}
var draftReceipt = idPaths{draftID: "draft_id", messageID: toolArgMessageID, conversationID: "conversation_id"}
var resultIDs = map[string]idPaths{
	"prepare_kata_evidence":          {messageID: "untrusted_text.evidence.reference.message_id"},
	"get_kata_issue_context":         {messageID: "untrusted_text.passages.evidence.reference.message_id"},
	"list_people_sweep_history":      {personID: "attempts.person_id"},
	ToolSearchMessages:               messagePage,
	ToolSearchMetadata:               messagePage,
	ToolSearchMessageBodies:          messagePage,
	ToolSemanticSearchMessages:       messagePage,
	ToolListMessages:                 messagePage,
	ToolSearchByDomains:              messagePage,
	ToolGetMessage:                   {messageID: "id related_message_id linked_message_ids", conversationID: "conversation_id"},
	ToolListThread:                   {messageID: "message_id messages.id", conversationID: "conversation_id"},
	ToolListChanges:                  {messageID: "messages.id", conversationID: "messages.conversation_id"},
	ToolFindSimilarMessages:          {messageID: "seed_message_id messages.id", conversationID: "messages.conversation_id"},
	ToolExportEML:                    {messageID: toolArgMessageID, conversationID: "conversation_id"},
	ToolGetMessageRecords:            {messageID: toolArgMessageID},
	ToolGetMessageTags:               {messageID: toolArgMessageID},
	ToolGetEmailFamily:               {messageID: "anchor_message_id members.message_id", conversationID: "members.conversation_id"},
	ToolFindChat:                     {messageID: "results.message_id", conversationID: "results.conversation_id"},
	ToolSearchVisualAttachments:      {messageID: "results.message_id", conversationID: "results.conversation_id"},
	ToolSearchMedia:                  {messageID: "results.message_id attachments.results.message_id", conversationID: "results.conversation_id attachments.results.conversation_id"},
	ToolSearchPersonFiles:            {messageID: "files.message_id", conversationID: "files.conversation_id"},
	ToolRunSavedView:                 {messageID: "rows.anchor_message_id files.message_id", conversationID: "rows.conversation_id files.conversation_id"},
	toolExploreDeletionSelection:     {rowKey: "rows.key", messageID: "rows.anchor_message_id", conversationID: "rows.conversation_id"},
	ToolListCalendarEvents:           {messageID: "occurrences.message_id occurrences.series_message_id occurrences.ref unexpandable.message_id"},
	ToolGetMeetingRecord:             {messageID: "message_ids links.ref unexpandable.message_id"},
	ToolSuggestMeetingLinks:          {messageID: "suggestions.ref suggestions.member_message_id unexpandable.message_id"},
	ToolGetMeetingContext:            {messageID: "meetings.meeting.message_id", conversationID: "meetings.meeting.conversation_id"},
	ToolListMeetingActionItems:       {messageID: "rows.meeting.message_id", conversationID: "rows.meeting.conversation_id"},
	ToolTimeline:                     {personID: "timeline.person.person_id", messageID: "timeline.anchor.ref timeline.calendar_warnings.ref"},
	"list_open_loops":                {messageID: "items.anchor_message_id items.question_message_ids", personID: "items.counterparty.person_id", conversationID: "items.conversation_id"},
	"close_open_loop":                {messageID: "anchor_message_id"},
	"snooze_open_loop":               {messageID: "anchor_message_id"},
	"reopen_open_loop":               {messageID: "anchor_message_id"},
	ToolDraftGet:                     {draftID: "draft_id data.draft_id", messageID: "message_id data.message_id", conversationID: "conversation_id data.conversation_id"},
	ToolDraftCompose:                 draftReceipt,
	ToolDraftReply:                   draftReceipt,
	ToolDraftForward:                 draftReceipt,
	ToolDraftEdit:                    draftReceipt,
	ToolSearchPeople:                 {personID: "rows.person_id"}, // rows.id is a participant.
	ToolListDirectoryPeople:          {personID: "people.id"},
	ToolSearchSemanticPeople:         {personID: "results.person_id"},
	ToolFindContactCandidates:        {personID: "candidates.person_id"},
	ToolGetPersonProfile:             {personID: "person_id relationships.counterpart_person_id contact_state.introducer.person_id"},
	ToolGetPersonNotes:               {personID: toolArgPersonID},
	ToolGetPersonCard:                {personID: "card.person.person_id candidates.person_id"},
	ToolGetPersonMessagingRoutes:     {personID: toolArgPersonID, conversationID: "routes.items.conversation_id"},
	ToolPreviewPersonTiers:           {personID: "people.person_id"},
	ToolExplainPersonTier:            {personID: toolArgPersonID},
	ToolCreatePerson:                 {personID: "id"},
	ToolPromotePerson:                {personID: "id"},
	ToolGetPersonMergeContext:        {personID: "survivor.id absorbed.id"},
	ToolListRelationships:            {personID: "rows.person_id"},
	ToolGetIdentityMatch:             {personID: "left_person.person_id right_person.person_id"},
	ToolListIdentityMatches:          {personID: "candidates.left_person.person_id candidates.right_person.person_id"},
	ToolAcceptIdentityMatch:          {personID: "candidate.left_person.person_id candidate.right_person.person_id"},
	ToolRejectIdentityMatch:          {personID: "candidate.left_person.person_id candidate.right_person.person_id"},
	ToolPreviewCardDAVPublication:    {personID: toolArgPersonID},
	"get_person_record_history":      {personID: "person.id"},
	"list_person_merges":             {personID: "merges.merge.survivor_person_id merges.merge.absorbed_person_id merges.merge.current_person_id"},
	"get_person_merge":               {personID: "merge.survivor_person_id merge.absorbed_person_id merge.current_person_id"},
	"split_person_merge":             {personID: "source_person.id new_person.id"},
	"list_person_fact_claims":        {personID: "evidence.subject_person_id"},
	ToolGetCardDAVPublication:        {personID: toolArgPersonID},
	"get_person_edit_context":        {personID: "person.id"},
	"get_person_record":              {personID: "profile.person.id"},
	"get_participant_identity":       {personID: "profile.id"},
	"get_person_network":             {personID: "root_person_id"},
	"get_person_relationship_record": {personID: "relationship.source_person_id relationship.target_person_id"},
	"list_person_relationships":      {personID: "list.relationships.relationship.source_person_id list.relationships.relationship.target_person_id list.relationships.counterpart_person_id"},

	"list_person_relationship_reviews": {personID: "list.reviews.person_id list.reviews.matched_person_id"},
	"list_person_attributes":           {personID: toolArgPersonID},
	"list_person_brief_versions":       {personID: "enrollment.person_id"},
}

func returnedIDs(name string, output any) []archiveID {
	paths := resultIDs[name]
	if paths == nil || output == nil {
		return nil
	}
	// With JSON v2, the SDK's json.RawMessage aliases jsontext.Value.
	raw, ok := output.(jsontext.Value)
	if !ok {
		return nil
	}
	var root map[string]any
	if json.Unmarshal(raw, &root, jsonexact.PreserveNumbers) != nil || root["error"] != nil {
		return nil
	}
	if name == ToolGetMeetingContext {
		// Only v1 JSON packets declare these paths. Requested and omitted IDs
		// are bookkeeping, not meetings included in the rendered packet.
		if root["format"] != "json" || numericID(root["schema_version"]) != "1" {
			return nil
		}
		content, _ := root["content"].(string)
		root = nil
		if json.Unmarshal([]byte(content), &root, jsonexact.PreserveNumbers) != nil || numericID(root["schema_version"]) != "1" {
			return nil
		}
	}
	var ids []archiveID
	collect := func(value any, paths idPaths) {
		for kind, fields := range paths {
			for path := range strings.FieldsSeq(fields) {
				walkIDPath(value, path, func(raw any) {
					var id string
					if kind == draftID || kind == rowKey {
						id, _ = raw.(string)
					} else if kind == messageID && (path == "ref" || strings.HasSuffix(path, ".ref") || path == "anchor_ref") {
						text, _ := raw.(string)
						ids = appendReference(ids, text, name == ToolTimeline)
						return
					} else {
						id = numericID(raw)
					}
					if id != "" {
						ids = append(ids, archiveID{kind, id})
					}
				})
			}
		}
	}
	if name == ToolSearchMedia {
		// A failed search in one source can coexist with hits in the other.
		if root["recordings_error"] != nil {
			delete(root, "results")
		}
		if attachments, ok := root["attachments"].(map[string]any); ok && attachments["error"] != nil {
			delete(root, "attachments")
		}
	}
	collect(root, paths)
	if name == ToolGetPersonCard && numericID(root["schema_version"]) == "1" {
		for _, path := range []string{"card.items.cite.ref", "card.items.cite.evidence_ref", "card.meetings.recent.ref", "card.last_interaction.ref", "card.brief.citations", "card.brief.evidence"} {
			walkIDPath(root, path, func(raw any) {
				ref, _ := raw.(string)
				if !personcard.ValidCitationRef(ref) {
					return
				}
				if prefix, value, _ := strings.Cut(ref, ":"); prefix == "message" || prefix == "meeting" {
					ref = "msg:" + value
				}
				ids = appendReference(ids, ref, false)
			})
		}
	}
	if name == ToolFindChat || name == ToolListMessages {
		path := "results"
		if name == ToolListMessages {
			path = "data"
		}
		walkIDPath(root, path, func(raw any) {
			row, _ := raw.(map[string]any)
			source := numericID(row[toolArgSourceID])
			chat, _ := row["source_conversation_id"].(string)
			if source != "" && chat != "" && (name == ToolListMessages || row["source_type"] == "beeper") {
				ids = append(ids, providerChat(source, chat))
			}
		})
	}
	if name == "get_person_network" {
		walkIDPath(root, "nodes", func(value any) {
			node, _ := value.(map[string]any)
			if node["kind"] == "person" {
				collect(node, idPaths{personID: "entity_id"})
			}
		})
	}
	if name == ToolTimeline {
		for _, path := range []string{"open_loops", "upcoming", "days.meetings", "days.bursts", "days.notes", "history"} {
			walkIDPath(root["timeline"], path, func(entry any) {
				collect(entry, idPaths{messageID: "ref anchor_ref burst.anchor_message_id meeting.linked_transcript_ids open.args.id", conversationID: "open.args.conversation_id", personID: "meeting.attendees.person_id burst.people.person_id message.people.person_id loop.person.person_id"})
			})
		}
	}
	return ids
}

func walkIDPath(value any, path string, visit func(any)) {
	if items, ok := value.([]any); ok {
		for _, item := range items {
			walkIDPath(item, path, visit)
		}
		return
	}
	if path == "" {
		visit(value)
		return
	}
	if object, ok := value.(map[string]any); ok {
		key, rest, _ := strings.Cut(path, ".")
		if child, ok := object[key]; ok {
			walkIDPath(child, rest, visit)
		}
	}
}

func appendReference(ids []archiveID, text string, allowConversation bool) []archiveID {
	if value, ok := strings.CutPrefix(text, "conv:"); ok && allowConversation {
		if n, err := strconv.ParseInt(value, 10, 64); err == nil && n > 0 {
			return append(ids, archiveID{conversationID, strconv.FormatInt(n, 10)})
		}
	} else if ref, err := store.ParseMeetingLinkRef(text); err == nil {
		if strings.Contains(text, "@") {
			ids = append(ids, archiveID{occurrenceID, text})
		}
		return append(ids, archiveID{messageID, strconv.FormatInt(ref.MessageID, 10)})
	}
	return ids
}
