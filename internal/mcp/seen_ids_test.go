package mcp

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/meetingcontent"
	"go.kenn.io/msgvault/internal/peoplebrowser"
	"go.kenn.io/msgvault/internal/personcard"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/query/querytest"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/timeline"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func seenMessageEngine(ids ...int64) *querytest.MockEngine {
	e := &querytest.MockEngine{Messages: map[int64]*query.MessageDetail{}}
	for _, id := range ids {
		e.Messages[id] = testutil.NewMessageDetail(id).WithConversationID(3).BuildPtr()
	}
	return e
}
func readSeenTool(t *testing.T, session *sdkmcp.ClientSession, name string, args map[string]any) {
	t.Helper()
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
	require.NoError(t, err)
	require.False(t, result.IsError, "%v", task5SDKResultText(result))
}
func readDraftTarget(t *testing.T, s *sdkmcp.ClientSession, args map[string]any) {
	t.Helper()
	if id := args["draft_id"]; id != nil {
		readSeenTool(t, s, ToolDraftGet, map[string]any{"draft_id": id})
	}
	if args["message_id"] != nil || args["reply_to"] != nil {
		readSeenTool(t, s, ToolGetMessage, map[string]any{"id": 7})
	}
}
func afterMessageRead(t *testing.T, opts ServeOptions, name string, args map[string]any) map[string]any {
	t.Helper()
	opts.Engine = seenMessageEngine(7)
	session := draftConfirmationSession(t, opts)
	readSeenTool(t, session, ToolGetMessage, map[string]any{"id": 7})
	return confirmedSessionCall(t, session, name, args, true)
}

func TestSeenIDsDraftReply(t *testing.T) {
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}}
	opts := ServeOptions{Engine: seenMessageEngine(7, 8), Drafts: runner, DraftCommands: []string{"draft-reply", "draft-edit", "draft-compose"}}
	session := task5ConnectClient(t, opts, true)
	readSeenTool(t, session, ToolGetMessage, map[string]any{"id": 7})
	reply := func(s *sdkmcp.ClientSession, id int) *sdkmcp.CallToolResult {
		t.Helper()
		result, err := s.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolDraftReply, Arguments: map[string]any{"message_id": id, "body": "hello", "source_id": 12}})
		require.NoError(t, err)
		return result
	}
	refused := reply(session, 8)
	require.True(t, refused.IsError)
	assert.False(t, refused.NeedsInput())
	for _, part := range []string{"message_id", "8", "get_message", "reconnect"} {
		assert.Contains(t, task5SDKResultText(refused), part)
	}
	assert.Contains(t, task5SDKResultText(reply(session, 3)), "conversation ID")
	assert.Zero(t, runner.calls)
	readSeenTool(t, session, ToolGetMessage, map[string]any{"id": 8})
	require.False(t, reply(session, 8).IsError)
	assert.Equal(t, []string{"12"}, runner.request.Flags["source-id"])
	readSeenTool(t, session, ToolDraftEdit, map[string]any{"draft_id": "managed", "revision": 1, "body": "edit"})
	assert.True(t, reply(task5ConnectClient(t, opts, true), 8).IsError)
	assert.Equal(t, 2, runner.calls)
}
func TestSeenIDsKinds(t *testing.T) {
	s := newSeenIDs(true)
	h, token := s.history(idSession{}, true)
	key := idSession{token: token}
	h.remember([]archiveID{{personID, "7"}, {messageID, "7"}, {messageID, "8"}, {conversationID, "8"}, {rowKey, "opaque"}})
	for _, tc := range []struct {
		args map[string]any
		bad  string
	}{
		{map[string]any{"message_id": 7.0, "question_message_ids": []any{7.0, 9.0}}, "question_message_ids[1]"},
		{map[string]any{"conversation": 8.0, "reply_to": 7.0}, ""},
		{map[string]any{"source_person_id": 7.0, "target_person_id": 8.0}, "target_person_id"},
		{map[string]any{"survivor_person_id": 8.0, "absorbed_person_id": 7.0}, "survivor_person_id"},
		{map[string]any{"survivor_person_id": 7.0, "absorbed_person_id": 8.0}, "absorbed_person_id"},
		{map[string]any{"person_id": jsontext.Value("7")}, ""},
		{map[string]any{"person_id": jsontext.Value("8")}, "person_id"},
		{map[string]any{"left": "msg:7", "right": "evt:8"}, ""},
		{map[string]any{"left": "msg:7", "right": "evt:9"}, "right"},
		{map[string]any{"left": "bad"}, "msg:"},
		{map[string]any{"draft_id": "opaque"}, "draft_get"},
		{map[string]any{"selection": map[string]any{"exclusions": []any{"opaque", "other"}}}, "selection.exclusions[1]"},
		{map[string]any{"message_id": 9.0, "dry_run": true}, ""},
	} {
		err := s.check(key, tc.args)
		if tc.bad == "" {
			require.NoError(t, err)
		} else {
			require.ErrorContains(t, err, tc.bad)
		}
	}
}

func TestSeenIDsWindow(t *testing.T) {
	s := newSeenIDs(true)
	require.Equal(t, 2000, s.limit)
	s.limit = 3
	now := time.Now()
	s.now = func() time.Time { return now }
	h, token := s.history(idSession{}, true)
	key := idSession{token: token}
	keys := make([]any, s.limit)
	for i := range keys {
		value := strconv.Itoa(i)
		keys[i] = value
		h.remember([]archiveID{{rowKey, value}})
	}
	for _, field := range []string{"exclusions", "row_keys"} {
		check := func(extra string) error {
			return s.check(key, map[string]any{"selection": map[string]any{field: slices.Concat(keys, []any{extra})}})
		}
		require.NoError(t, check("0"))
		require.ErrorContains(t, check("new"), "Never split exclusions")
	}
	h.remember([]archiveID{{rowKey, "0"}, {rowKey, "new"}})
	assert.True(t, h.has(archiveID{rowKey, "0"}))
	assert.False(t, h.has(archiveID{rowKey, "1"}))
	now = now.Add(confirmationChallengeTTL)
	require.ErrorContains(t, s.check(key, map[string]any{"selection": map[string]any{"row_keys": []any{"0"}}}), "explore_deletion_selection")
}

func TestReturnedIDs(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       []archiveID
	}{
		{ToolGetMeetingContext, `{"schema_version":2,"format":"json","content":"{\"schema_version\":1,\"meetings\":[{\"meeting\":{\"message_id\":1}}]}"}`, nil},
		{ToolGetMeetingContext, `{"schema_version":1,"format":"json","content":"{\"schema_version\":2,\"meetings\":[{\"meeting\":{\"message_id\":1}}]}"}`, nil},
		{ToolQuerySQL, `{"data":[{"id":1,"person_id":2}]}`, nil},
		{ToolSearchMessages, `{"data":[{"id":7,"conversation_id":8,"source_message_id":"9","matches":[{"id":10}]}],"generation":{"id":11}}`, []archiveID{{messageID, "7"}, {conversationID, "8"}}},
		{ToolSearchPeople, `{"rows":[{"id":1,"person_id":2}]}`, []archiveID{{personID, "2"}}},
		{ToolFindChat, `{"results":[{"message_id":3,"conversation_id":4}]}`, []archiveID{{messageID, "3"}, {conversationID, "4"}}},
		{"list_person_attributes", `{"person_id":9007199254740993,"attributes":[{"value":{"person_id":7}}]}`, []archiveID{{personID, "9007199254740993"}}},
		{ToolDraftGet, `{"data":[{"draft_id":"007"}]}`, []archiveID{{draftID, "007"}}},
		{ToolSearchMedia, `{"results":[],"recordings_error":{},"attachments":{"results":[{"message_id":7}]}}`, []archiveID{{messageID, "7"}}},
		{ToolSearchMedia, `{"results":[{"message_id":8}],"attachments":{"error":{},"results":[]}}`, []archiveID{{messageID, "8"}}},
		{toolExploreDeletionSelection, `{"rows":[{"key":"k","anchor_message_id":5}],"predicate":{"message_id":6}}`, []archiveID{{rowKey, "k"}, {messageID, "5"}}},
	} {
		assert.ElementsMatch(t, tc.want, returnedIDs(tc.name, jsontext.Value(tc.body)), tc.name)
	}
}

func TestSeenIDsSharedServer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		seen := newSeenIDs(false)
		runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}}
		engine := seenMessageEngine(7, 8)
		engine.Messages[7].MessageType = "slack"
		engine.Messages[8].MessageType = "email"
		server := newMCPServer(ServeOptions{seen: seen, Engine: engine, Drafts: runner, DraftCommands: []string{"draft-reply"}}, true)
		first, second := task5ConnectServer(t, server), task5ConnectServer(t, server)
		readSeenTool(t, first, ToolGetMessage, map[string]any{"id": 7})
		readSeenTool(t, second, ToolGetMessage, map[string]any{"id": 8})
		for _, tc := range []struct {
			session *sdkmcp.ClientSession
			unseen  int
		}{{first, 8}, {second, 7}} {
			result, err := tc.session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolDraftReply, Arguments: map[string]any{"message_id": tc.unseen, "body": "reply"}})
			require.NoError(t, err)
			assert.True(t, result.IsError)
		}
		assert.Zero(t, runner.calls)
		readSeenTool(t, second, ToolGetMessage, map[string]any{"id": 7})
		readSeenTool(t, second, ToolDraftReply, map[string]any{"message_id": 7, "body": "reply"})
		readSeenTool(t, second, ToolDraftReply, map[string]any{"message_id": 8, "body": "reply"})
		require.NoError(t, first.Close())
		require.NoError(t, second.Close())
		synctest.Wait()
		seen.mu.Lock()
		defer seen.mu.Unlock()
		require.Empty(t, seen.histories)
	})
}

func TestSeenIDsContextLimit(t *testing.T) {
	seen := newSeenIDs(true)
	now := time.Now()
	seen.now = func() time.Time { return now }
	_, first := seen.history(idSession{}, true)
	for range 32 {
		now = now.Add(time.Second)
		seen.history(idSession{}, true)
	}
	assert.Len(t, seen.histories, 32)
	assert.NotContains(t, seen.histories, idSession{token: first})
	seen.close()
	assert.Empty(t, seen.histories)
}

type seenOperationBackend struct {
	operationalTestBackend

	output any
}

func (b seenOperationBackend) ExecuteOperation(context.Context, string, map[string]any) (*OperationResult, error) {
	if data, ok := b.output.([]byte); ok {
		return &OperationResult{Data: data}, nil
	}
	return &OperationResult{Output: b.output}, nil
}

func TestSeenPeopleFromOperations(t *testing.T) {
	reviews, err := json.Marshal(generated.RelationshipReviewsResponse{Reviews: []generated.RelationshipReview{{ID: 8, PersonID: 7, MatchedPersonID: new(int64(9)), Status: "pending"}}})
	require.NoError(t, err)
	for _, tc := range []struct {
		name   string
		args   map[string]any
		output any
	}{
		{"get_participant_identity", map[string]any{"participant_id": 8}, generated.PersonSummary{
			ID: 8, DisplayLabel: "Example", CacheRevision: "1", Profile: &generated.PersonProfile{ID: 7},
			Identifiers: []generated.PersonIdentifier{}, SourceCounts: []generated.SourceCount{},
		}},
		{"list_person_relationship_reviews", map[string]any{}, reviews},
		{ToolGetPersonProfile, map[string]any{"person_id": 9}, nil},
		{"get_person_network", map[string]any{"person_id": 1}, generated.PersonNetwork{
			RootPersonID: 1, Depth: 1, Edges: []generated.NetworkEdge{},
			Nodes: []generated.NetworkNode{
				{Kind: "person", EntityID: 7, ID: "person:7", Label: "Person"},
				{Kind: "organization", EntityID: 8, ID: "organization:8", Label: "Organization"},
			},
		}},
		{"list_open_loops", map[string]any{}, generated.LoopListResponse{Items: []generated.LoopItem{{
			AnchorMessageID: 44, ConversationID: 42, Channel: "email", Kind: "reply_owed",
			Counterparty:       generated.LoopCounterparty{PersonID: new(int64(7)), ParticipantID: 8},
			QuestionMessageIds: []int64{44}, Summary: "Question",
		}}}},
		{"list_people_sweep_history", map[string]any{}, SweepHistory{Runs: []SweepHistoryRun{}, Attempts: []SweepHistoryAttempt{{PersonID: 7, Status: "completed"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := ServeOptions{
				Operations:             seenOperationBackend{output: tc.output},
				OperationCapabilities:  []string{tc.name, "set_person_tracking"},
				OperationWriteFamilies: []OperationFamily{OperationFamilyPersonFacts},
			}
			if tc.name == ToolGetPersonProfile {
				opts.PeopleBackend = &profileReadingPeopleBackend{profile: &peoplebrowser.PersonProfile{
					Person: store.Person{ID: 9, VCardUID: "person-9"}, ContactState: &store.ContactState{
						PersonID: 9, Introducer: &store.FirstContactIntroducer{PersonID: new(int64(7)), ParticipantID: 8},
					},
				}}
			}
			session := draftConfirmationSession(t, opts)
			readSeenTool(t, session, tc.name, tc.args)
			track := func(id int) *sdkmcp.CallToolResult {
				t.Helper()
				result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "set_person_tracking", Arguments: map[string]any{"person_id": id, "tracked": true}})
				require.NoError(t, err)
				return result
			}
			refused := track(8)
			require.True(t, refused.IsError)
			require.False(t, refused.NeedsInput())
			pending := track(7)
			require.True(t, pending.NeedsInput(), "%v", pending.Content)
			if tc.name == "list_person_relationship_reviews" || tc.name == ToolGetPersonProfile {
				require.True(t, track(9).NeedsInput())
			}
		})
	}
}

type partialMediaSearcher struct{}

func (partialMediaSearcher) SearchMedia(context.Context, daemonclient.MediaSearchOptions) (generated.MediaSearchResponse, error) {
	return generated.MediaSearchResponse{
		ActualMode: "unavailable", Coverage: generated.SearchCoverage{State: "unknown"},
		RecordingsError: &generated.ErrorResponse{ErrorData: "unavailable"},
		Degradations:    []string{}, Results: []generated.MediaSearchResult{},
		Attachments: &generated.MediaAttachmentSearch{
			RequestedMode: "lexical", ActualMode: "lexical", Coverage: generated.SearchCoverage{State: "complete"},
			Degradations: []string{}, Results: []generated.MediaAttachmentResult{{MessageID: 11, ConversationID: 12, AttachmentID: 13, Filename: "notes.pdf"}},
		},
	}, nil
}

func TestSeenAttachmentAfterRecordingSearchFailure(t *testing.T) {
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"d1"}`}}
	session := task5ConnectClient(t, ServeOptions{MediaSearcher: partialMediaSearcher{}, Drafts: runner, DraftCommands: []string{"draft-reply"}}, true)
	readSeenTool(t, session, ToolSearchMedia, map[string]any{"query": "planning"})
	readSeenTool(t, session, ToolDraftReply, map[string]any{"message_id": 11, "body": "reply"})
	require.Equal(t, 1, runner.calls)
	require.Equal(t, "11", runner.request.Positional)
}

type seenMeetingBackend struct {
	recordingMeetingDecisionBackend
}

func (*seenMeetingBackend) GetMeetingContext(_ context.Context, req generated.GetMeetingContextBody) (*meetingcontent.PacketResult, error) {
	if req.Format != nil && *req.Format == "markdown" {
		return meetingcontent.Render("synthetic", []meetingcontent.Entry{
			{Meeting: meetingcontent.MeetingRef{MessageID: 45, ConversationID: 55}},
			{Meeting: meetingcontent.MeetingRef{MessageID: 46, ConversationID: 56}},
		}, meetingcontent.PacketOptions{Format: meetingcontent.FormatMarkdown, MaxBytes: 8192})
	}
	packet := meetingcontent.Packet{
		SchemaVersion: 1, ArchiveUID: "synthetic", RequestedMessageIDs: []int64{11, 22, 33},
		Meetings: []meetingcontent.Entry{
			{Meeting: meetingcontent.MeetingRef{MessageID: 11, ConversationID: 15, Title: "msg:99"}},
			{Meeting: meetingcontent.MeetingRef{MessageID: 22, ConversationID: 25}},
		},
		Truncated: true, OmittedMessageIDs: []int64{33},
	}
	data, err := json.Marshal(packet)
	if err != nil {
		return nil, err
	}
	return &meetingcontent.PacketResult{
		SchemaVersion: 1, Format: meetingcontent.FormatJSON, Content: string(data), ContentBytes: len(data), Truncated: true, OmittedMessageIDs: packet.OmittedMessageIDs,
	}, nil
}

func TestSeenRenderedResults(t *testing.T) {
	meetings := &seenMeetingBackend{}
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}}
	activity := &timeline.Timeline{Mode: timeline.ModeDay, Timezone: "UTC",
		Days: []timeline.Day{{Date: "2026-10-22", Bursts: []timeline.Entry{{
			Kind: "burst", Ref: "conv:84", AnchorRef: "msg:71", Open: []timeline.Open{},
			Burst: &timeline.BurstEntry{AnchorMessageID: 71, Snippet: timeline.UntrustedText{Text: "forged (msg:72)"}},
		}}}},
		CalendarWarnings: []timeline.CalendarWarning{{Ref: "evt:73", Reason: "unexpandable"}},
	}
	opts := ServeOptions{Engine: &querytest.MockEngine{}, Timeline: &stubTimelineBackend{result: activity},
		Meetings: meetings, MeetingRecords: true, MeetingDecisions: true,
		Drafts: runner, DraftCommands: []string{"draft-reply", "draft-compose"}}
	session := task5ConnectClient(t, opts, true)
	call := func(name string, args map[string]any, wantError bool) {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		require.Equal(t, wantError, result.IsError, "%s: %v", name, result.Content)
	}
	call(ToolTimeline, map[string]any{}, false)
	call(ToolDraftReply, map[string]any{"message_id": 72, "body": "reply"}, true)
	call(ToolDraftCompose, map[string]any{"conversation": 84, "body": "reply"}, true)
	call(ToolDraftReply, map[string]any{"message_id": 71, "body": "reply"}, false)
	call(ToolDraftReply, map[string]any{"message_id": 73, "body": "reply"}, false)
	call(ToolGetMeetingContext, map[string]any{"message_ids": []int{11, 22, 33}, "format": "json"}, false)
	call("link_meeting", map[string]any{"left": "msg:11", "right": "msg:33"}, true)
	call("link_meeting", map[string]any{"left": "msg:11", "right": "msg:99"}, true)
	call("link_meeting", map[string]any{"left": "msg:11", "right": "msg:22"}, false)
	call(ToolDraftCompose, map[string]any{"conversation": 15, "body": "reply"}, false)
	require.Len(t, meetings.calls, 1)

	call(ToolGetMeetingContext, map[string]any{"message_ids": []int{45, 46}, "format": "markdown"}, false)
	call("link_meeting", map[string]any{"left": "msg:45", "right": "msg:46"}, false)
	call(ToolDraftCompose, map[string]any{"conversation": 55, "body": "reply"}, false)
	require.Len(t, meetings.calls, 2)

	// Do not let the Markdown warning seed the JSON lookup.
	session = task5ConnectClient(t, opts, true)
	call(ToolTimeline, map[string]any{"format": "json"}, false)
	call(ToolDraftCompose, map[string]any{"conversation": 84, "body": "reply"}, false)
	call(ToolDraftReply, map[string]any{"message_id": 73, "body": "reply"}, false)
	call(ToolDraftReply, map[string]any{"message_id": 72, "body": "reply"}, true)

	handler, closeHandler := NewHTTPHandler(opts, HTTPOptions{AllowWrites: true})
	t.Cleanup(closeHandler)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := task5ConnectTransport(t.Context(), t, &sdkmcp.StreamableClientTransport{Endpoint: server.URL + "/mcp"})
	lookup, err := client.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolTimeline, Arguments: map[string]any{}})
	require.NoError(t, err)
	require.False(t, lookup.IsError)
	token, ok := lookup.Meta["id_context"].(string)
	require.True(t, ok)
	readSeenTool(t, client, ToolDraftReply, map[string]any{"message_id": 71, "body": "reply", "id_context": token})
}

func TestSeenMeetingOccurrence(t *testing.T) {
	backend := &recordingMeetingDecisionBackend{}
	session := task5ConnectClient(t, ServeOptions{
		Engine: seenMessageEngine(7), Meetings: backend, MeetingRecords: true, MeetingDecisions: true, CalEvents: &calendarEventsTestBackend{},
	}, true)
	readSeenTool(t, session, ToolGetMessage, map[string]any{"id": 7})
	readSeenTool(t, session, ToolListCalendarEvents, map[string]any{"from": "2027-03-01T00:00:00Z", "to": "2027-03-02T00:00:00Z"})
	args := map[string]any{"left": "msg:7", "right": "evt:9@20270302"}
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "link_meeting", Arguments: args})
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, task5SDKResultText(result), ToolListCalendarEvents)
	require.Empty(t, backend.calls)
	args["right"] = "evt:9@20270301"
	readSeenTool(t, session, "link_meeting", args)
	require.Len(t, backend.calls, 1)
}

func TestSeenConversationRecovery(t *testing.T) {
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}}
	engine := &querytest.MockEngine{ListResults: []query.MessageSummary{{ID: 7, ConversationID: 42}}}
	session := task5ConnectClient(t, ServeOptions{Engine: engine, Drafts: runner, DraftCommands: []string{"draft-compose"}}, true)
	args := map[string]any{"conversation": 42, "body": "reply"}
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolDraftCompose, Arguments: args})
	require.NoError(t, err)
	require.True(t, result.IsError)
	require.Contains(t, task5SDKResultText(result), "list_messages(conversation_id=42)")
	require.Zero(t, runner.calls)
	readSeenTool(t, session, ToolListMessages, map[string]any{"conversation_id": 42})
	readSeenTool(t, session, ToolDraftCompose, args)
	require.Equal(t, 1, runner.calls)
}

type seenChatBackend struct{}

func (seenChatBackend) SearchChats(_ context.Context, q store.ChatDiscoveryQuery) (*store.ChatDiscoveryPage, error) {
	chat := "first@example.com"
	if q.Query == "second" {
		chat = "second@example.com"
	}
	return &store.ChatDiscoveryPage{Results: []store.ChatDiscoveryResult{{
		MessageID: 7, ConversationID: 8, SourceID: 10, SourceType: "beeper", SourceConversationID: chat,
	}}}, nil
}

func TestSeenBeeperRecipient(t *testing.T) {
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}, sources: []daemonclient.CLIAccount{
		{ID: 9, Type: "imap", Identifier: "mail"},
		{ID: 10, Type: "beeper", Identifier: "phone", Alias: "work"},
		{ID: 11, Type: "beeper", Identifier: "other"},
	}}
	opts := ServeOptions{Engine: &querytest.MockEngine{}, ChatDiscoveryBackend: seenChatBackend{}, Drafts: runner, DraftCommands: []string{"draft-compose"}, ConfirmSensitiveDrafts: true}
	session := draftConfirmationSession(t, opts)
	refuse := func(s *sdkmcp.ClientSession, args map[string]any) {
		t.Helper()
		result, err := s.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolDraftCompose, Arguments: args})
		require.NoError(t, err)
		require.True(t, result.IsError)
		require.False(t, result.NeedsInput())
		require.Contains(t, task5SDKResultText(result), ToolFindChat)
	}
	readSeenTool(t, session, ToolFindChat, map[string]any{"query": "first"})
	args := map[string]any{"account": "WORK", "to": []string{" second@example.com "}, "body": "4111111111111111"}
	refuse(session, args)
	require.Zero(t, runner.calls)
	args["body"] = "hello"
	readSeenTool(t, session, ToolFindChat, map[string]any{"query": "second"})
	readSeenTool(t, session, ToolDraftCompose, args)
	require.Equal(t, []string{"10"}, runner.request.Flags["source-id"])
	refuse(draftConfirmationSession(t, opts), args)
	delete(args, "account")
	args["source_id"] = 10
	readSeenTool(t, session, ToolDraftCompose, args)
	args["source_id"] = 11
	refuse(session, args)
	delete(args, "source_id")
	args["account"] = "mail"
	args["to"] = []string{"unseen@example.com"}
	readSeenTool(t, session, ToolDraftCompose, args)
	require.Equal(t, []string{"mail"}, runner.request.Flags["account"])
	require.Equal(t, 3, runner.calls)
}

func TestSeenCardCitations(t *testing.T) {
	card := personcard.Card{
		Person: personcard.Person{PersonID: 7},
		Items: []personcard.Item{
			{Cite: personcard.Cite{Kind: "message", Ref: "message:42"}, UntrustedText: personcard.ItemText{Text: "message:44"}},
			{Cite: personcard.Cite{Kind: "meeting", Ref: "meeting:43"}},
			{Cite: personcard.Cite{Kind: "message", Ref: "message:44"}, UntrustedText: personcard.ItemText{Text: strings.Repeat("x", 8192)}},
		},
		Meetings: personcard.Meetings{Recent: []personcard.RecentMeeting{{Ref: "evt:9@20270301"}}},
	}
	output, err := personcard.BuildResult("person:7", card, personcard.Options{MaxBytes: 4096})
	require.NoError(t, err)
	require.Equal(t, 1, output.Omitted.Items)
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}}
	meetings := &recordingMeetingDecisionBackend{}
	session := task5ConnectClient(t, ServeOptions{Engine: &querytest.MockEngine{}, PersonCardsBackend: &recordingPersonCardsBackend{result: output}, Meetings: meetings, MeetingRecords: true, MeetingDecisions: true, Drafts: runner, DraftCommands: []string{"draft-reply"}}, true)
	readSeenTool(t, session, ToolGetPersonCard, map[string]any{"ref": "person:7"})
	for _, id := range []int{42, 43, 44} {
		result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolDraftReply, Arguments: map[string]any{"message_id": id, "body": "reply"}})
		require.NoError(t, err)
		require.Equal(t, id == 44, result.IsError)
	}
	require.Equal(t, 2, runner.calls)
	args := map[string]any{"left": "msg:43", "right": "evt:9@20270302"}
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "link_meeting", Arguments: args})
	require.NoError(t, err)
	require.True(t, result.IsError)
	args["right"] = "evt:9@20270301"
	readSeenTool(t, session, "link_meeting", args)
	require.Len(t, meetings.calls, 1)
}
