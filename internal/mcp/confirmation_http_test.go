package mcp

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/apiprotocol"
)

func TestMCPHTTPConfirmationIsBoundToAuthenticatedListener(t *testing.T) {
	for _, otherKey := range []string{"key-a", "key-b"} {
		t.Run(otherKey, func(t *testing.T) {
			checks := assert.New(t)
			must := require.New(t)
			backend := &countingOperationalBackend{}
			opts := ServeOptions{Operations: backend, OperationCapabilities: []string{"sync_source"}, OperationWriteFamilies: []OperationFamily{OperationFamilySources}}
			issuer, closeIssuer := NewHTTPHandler(opts, HTTPOptions{APIKey: "key-a", AllowWrites: true})
			other, closeOther := NewHTTPHandler(opts, HTTPOptions{APIKey: otherKey, AllowWrites: true})
			defer closeIssuer()
			defer closeOther()
			call := func(handler http.Handler, key string, state any) (*httptest.ResponseRecorder, task3RPCResponse) {
				t.Helper()
				params := map[string]any{"name": "sync_source", "arguments": map[string]any{"account": "sender@example.com", "source_type": "gmail"}, "_meta": modernRequestMeta()}
				if state != nil {
					params["requestState"] = state
					params["inputResponses"] = map[string]any{"confirm": map[string]any{"action": "accept", "content": map[string]any{"confirm": true}}}
				}
				body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
				must.NoError(err)
				request := task3ModernRequest(t.Context(), "tools/call", "sync_source", string(body))
				request.Header.Set("Authorization", "Bearer "+key)
				return task3Serve(handler, request)
			}
			response, pending := call(issuer, "key-a", nil)
			task3RequireSuccess(t, response, pending)
			state := pending.Result["requestState"]
			must.NotEmpty(state)
			checks.Zero(backend.calls.Load())
			response, refused := call(other, otherKey, state)
			task3RequireSuccess(t, response, refused)
			checks.Equal(true, refused.Result["isError"])
			checks.Zero(backend.calls.Load())
			response, accepted := call(issuer, "key-a", state)
			task3RequireSuccess(t, response, accepted)
			checks.NotEqual(true, accepted.Result["isError"])
			checks.Equal(int32(1), backend.calls.Load())
			response, replay := call(issuer, "key-a", state)
			task3RequireSuccess(t, response, replay)
			checks.Equal(true, replay.Result["isError"])
			checks.Equal(int32(1), backend.calls.Load())
			response, pending = call(issuer, "key-a", nil)
			task3RequireSuccess(t, response, pending)
			must.NotEmpty(pending.Result["requestState"])
			closeIssuer()
			closeIssuer()
			response, refused = call(issuer, "key-a", pending.Result["requestState"])
			task3RequireSuccess(t, response, refused)
			checks.Equal(true, refused.Result["isError"])
			checks.Equal(int32(1), backend.calls.Load())
		})
	}
}

func TestDelegatedCatalogHasNoOwnerArchiveToolsOrResources(t *testing.T) {
	assertions := assert.New(t)
	opts := ServeOptions{DelegatedOnly: true}
	tools := toolsByName(t, rawListTools(t, opts, true))
	assertions.Len(tools, 2)
	assertions.Contains(tools, ToolSearchTools)
	assertions.Contains(tools, ToolSkills)
	response := rawModernCall(t, opts, HTTPOptions{}, "server/discover", nil)
	capabilities, ok := response.Result["capabilities"].(map[string]any)
	require.True(t, ok)
	assertions.NotContains(capabilities, "resources")
}

func TestHTTPSeenIDsBeforeConfirmation(t *testing.T) {
	runner := &draftTestRunner{lookup: true, result: DraftCommandResult{Stdout: `{"draft_id":"d1"}`}}
	opts := ServeOptions{Drafts: runner, DraftCommands: []string{"draft-delete", "draft-get"}}
	start := func() http.Handler {
		handler, closeHandler := NewHTTPHandler(opts, HTTPOptions{AllowWrites: true, APIKey: "shared"})
		t.Cleanup(closeHandler)
		return handler
	}
	handler := start()
	clientAddr := "192.0.2.1:1000"
	connection := t.Context()
	call := func(h http.Handler, name, draft string, token, state any) map[string]any {
		t.Helper()
		args := map[string]any{"draft_id": draft}
		if name == ToolDraftDelete {
			args["revision"] = 1
		}
		if token != nil {
			args["id_context"] = token
		}
		params := map[string]any{"name": name, "arguments": args, "_meta": modernRequestMeta()}
		if state != nil {
			params["requestState"] = state
			params["inputResponses"] = map[string]any{"confirm": map[string]any{"action": "accept", "content": map[string]any{"confirm": true}}}
		}
		body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": params})
		require.NoError(t, err)
		request := task3ModernRequest(connection, "tools/call", name, string(body))
		request.RemoteAddr = clientAddr
		request.Header.Set("X-Forwarded-For", "192.0.2.1:1000")
		request.Header.Set("Authorization", "Bearer shared")
		response, wire := task3Serve(h, request)
		task3RequireSuccess(t, response, wire)
		return wire.Result
	}
	lookup := call(handler, ToolDraftGet, "d1", nil, nil)
	meta, ok := lookup["_meta"].(map[string]any)
	require.True(t, ok, "%v", lookup)
	token, ok := meta["id_context"].(string)
	require.True(t, ok)
	text, err := json.Marshal(lookup["content"])
	require.NoError(t, err)
	assert.Contains(t, string(text), token)
	// Even a reconnect from the same host with a live handle starts empty.
	clientAddr = "192.0.2.1:2000"
	assert.Equal(t, true, call(handler, ToolDraftDelete, "d1", token, nil)["isError"])
	other := call(handler, ToolDraftGet, "d2", nil, nil)
	otherMeta, ok := other["_meta"].(map[string]any)
	require.True(t, ok)
	otherToken, ok := otherMeta["id_context"].(string)
	require.True(t, ok)
	require.NotEqual(t, token, otherToken)
	assert.Equal(t, true, call(handler, ToolDraftDelete, "d1", otherToken, nil)["isError"])
	clientAddr = "192.0.2.1:1000"
	pending := call(handler, ToolDraftDelete, "d1", token, nil)
	state := pending["requestState"]
	require.NotEmpty(t, state, "%v", pending)
	assert.Equal(t, true, call(handler, ToolDraftDelete, "d1", nil, state)["isError"])
	assert.Equal(t, true, call(start(), ToolDraftDelete, "d1", token, nil)["isError"])
	assert.Equal(t, true, call(handler, ToolDraftDelete, "d2", token, state)["isError"])
	assert.Zero(t, runner.calls)
	accepted := call(handler, ToolDraftDelete, "d1", token, state)
	assert.NotEqual(t, true, accepted["isError"], "%v", accepted)
	assert.Equal(t, 1, runner.calls)
	assert.NotContains(t, runner.request.Flags, "id-context")
	// Standalone and daemon HTTP servers set ConnContext. Even reusing the
	// same peer port cannot restore a previous connection's lookup history.
	connection = apiprotocol.WithConnection(t.Context(), nil)
	lookup = call(handler, ToolDraftGet, "d1", nil, nil)
	meta, ok = lookup["_meta"].(map[string]any)
	require.True(t, ok)
	token, ok = meta["id_context"].(string)
	require.True(t, ok)
	require.NotEmpty(t, call(handler, ToolDraftDelete, "d1", token, nil)["requestState"])
	connection = apiprotocol.WithConnection(t.Context(), nil)
	assert.Equal(t, true, call(handler, ToolDraftDelete, "d1", token, nil)["isError"])

}

func TestHTTPIDContextDiscovery(t *testing.T) {
	opts := ServeOptions{Engine: seenMessageEngine(7), Operations: operationalTestBackend{}, OperationCapabilities: []string{"list_person_attributes", "set_person_attribute"}, OperationWriteFamilies: []OperationFamily{OperationFamilyAttributes}}
	tools := toolsByName(t, rawListTools(t, opts, true))
	for _, name := range []string{ToolGetMessage, "list_person_attributes", "set_person_attribute"} {
		require.Contains(t, toolPropertyNames(t, tools[name]), "id_context")
		results := searchToolsResponse(t, opts, true, name, 20)
		var names []string
		for _, result := range results.Results {
			if result.Name == name {
				for _, input := range result.Inputs {
					names = append(names, input.Name)
				}
			}
		}
		assert.Contains(t, names, "id_context", name)
	}
	session := task5ConnectClient(t, opts, true)
	listed, err := session.ListTools(t.Context(), nil)
	require.NoError(t, err)
	for _, tool := range listed.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "id_context", tool.Name)
	}
}
