package mcp

import (
	"encoding/json/jsontext"
	"slices"
	"strconv"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/query/querytest"
	"go.kenn.io/msgvault/internal/testutil"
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
	now := time.Now()
	s.now = func() time.Time { return now }
	h, token := s.history(idSession{}, true)
	key := idSession{token: token}
	keys := make([]any, maxSeenIDs)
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
		{ToolQuerySQL, `{"data":[{"id":1,"person_id":2}]}`, nil},
		{ToolSearchMessages, `{"data":[{"id":7,"conversation_id":8,"source_message_id":"9","matches":[{"id":10}]}],"generation":{"id":11}}`, []archiveID{{messageID, "7"}, {conversationID, "8"}}},
		{ToolSearchPeople, `{"rows":[{"id":1,"person_id":2}]}`, []archiveID{{personID, "2"}}},
		{ToolFindChat, `{"results":[{"message_id":3,"conversation_id":4}]}`, []archiveID{{messageID, "3"}, {conversationID, "4"}}},
		{"list_person_attributes", `{"person_id":9007199254740993,"attributes":[{"value":{"person_id":7}}]}`, []archiveID{{personID, "9007199254740993"}}},
		{ToolDraftGet, `{"data":[{"draft_id":"007"}]}`, []archiveID{{draftID, "007"}}},
		{ToolSearchMedia, `{"results":[{"message_id":7}],"recordings_error":{}}`, nil},
		{toolExploreDeletionSelection, `{"rows":[{"key":"k","anchor_message_id":5}],"predicate":{"message_id":6}}`, []archiveID{{rowKey, "k"}, {messageID, "5"}}},
	} {
		assert.ElementsMatch(t, tc.want, returnedIDs(tc.name, jsontext.Value(tc.body)), tc.name)
	}
}

func TestSeenIDsSharedServer(t *testing.T) {
	seen := newSeenIDs(false)
	runner := &draftTestRunner{result: DraftCommandResult{Stdout: `{"draft_id":"managed"}`}}
	engine := seenMessageEngine(7, 8)
	engine.Messages[7].MessageType = "slack"
	engine.Messages[8].MessageType = "email"
	server := newMCPServer(ServeOptions{seen: seen, Engine: engine, Drafts: runner, DraftCommands: []string{"draft-reply"}}, true)
	connect := func() *sdkmcp.ClientSession {
		t.Helper()
		c, s := sdkmcp.NewInMemoryTransports()
		ss, err := server.Connect(t.Context(), s, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = ss.Close() })
		client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "session-test", Version: "1"}, nil)
		session, err := client.Connect(t.Context(), c, nil)
		require.NoError(t, err)
		t.Cleanup(func() { _ = session.Close() })
		return session
	}
	first, second := connect(), connect()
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
	require.Eventually(t, func() bool { seen.mu.Lock(); defer seen.mu.Unlock(); return len(seen.histories) == 0 }, time.Second, time.Millisecond)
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
