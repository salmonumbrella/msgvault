package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/daemonclient"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestAwaitMessageDelegated(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grants []string
		want   string
	}{
		{"masked", []string{"search.read", "message.read"}, "[verification content masked]"},
		{"authorized", []string{"search.read", "message.read", "verification.read"}, "Your verification code is 482913"},
		{"no detail", []string{"search.read"}, "permission_denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			source, _, err := testutil.CreateIndexedSourceMessage(t.Context(), st, "arrival@example.test", "existing", "history", "")
			require.NoError(t, err)
			srv := api.NewServerWithOptions(api.ServerOptions{Config: &config.Config{HomeDir: t.TempDir(), Data: config.DataConfig{DataDir: t.TempDir()}, Server: config.ServerConfig{APIKey: "owner-test-key", AgentAccess: true}}, Store: &storeAPIAdapter{store: st}, Logger: slog.New(slog.DiscardHandler)})
			// Release server resources before the fixture closes.
			t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
			server := httptest.NewServer(srv.Router())
			t.Cleanup(server.Close)
			owner, err := daemonclient.New(daemonclient.Config{URL: server.URL, APIKey: "owner-test-key", AllowInsecure: true})
			require.NoError(t, err)
			t.Cleanup(func() { _ = owner.Close() })
			require.Contains(t, daemonMCPServeOptions(t.Context(), owner, nil).OperationCapabilities, mcpserver.ToolAwaitMessage)
			session := mcpDraftTestSession(mcpDraftAgentContext(t, server, source.ID, tc.grants), t)
			require.Contains(t, mcpDraftToolNames(t, session), mcpserver.ToolAwaitMessage)
			call := func(args map[string]any) *sdkmcp.CallToolResult {
				result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: mcpserver.ToolAwaitMessage, Arguments: args})
				require.NoError(t, err)
				return result
			}
			start := call(map[string]any{})
			require.False(t, start.IsError, "%v", start.StructuredContent)
			page := start.StructuredContent.(map[string]any)
			require.Equal(t, "not_live", page["status"])
			require.NotEmpty(t, page["cursor"])
			require.NotEmpty(t, page["not_live_source_ids"])
			_, _, err = testutil.CreateIndexedSourceMessage(t.Context(), st, source.Identifier, "new", "Your verification code is 482913", "Your verification code is 482913")
			require.NoError(t, err)
			resumed := call(map[string]any{"cursor": page["cursor"]})
			out := resumed.StructuredContent.(map[string]any)
			if tc.name == "no detail" {
				require.True(t, resumed.IsError)
				assert.Equal(t, tc.want, out["error"])
				return
			}
			require.False(t, resumed.IsError)
			require.Equal(t, "message", out["status"])
			assert.NotEqual(t, page["cursor"], out["cursor"])
			msg := out["message"].(map[string]any)
			assert.Equal(t, tc.want, msg["subject"])
			assert.Equal(t, tc.want, msg["body"])
			if tc.name == "masked" {
				assert.NotContains(t, fmt.Sprint(out), "482913")
			}
		})
	}
}

func TestAwaitMessageChunks(t *testing.T) {
	var waits []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = fmt.Fprint(w, `{"status":"ok","api_schema_version":"5.135.0"}`)
		case "/api/v1/messages/changes":
			q := r.URL.Query()
			assert.Equal(t, "true", q.Get("arrivals"))
			assert.Equal(t, "1", q.Get("limit"))
			if len(waits) == 0 {
				assert.Equal(t, "now", q.Get("start"))
			} else {
				assert.Empty(t, q.Get("start"))
				assert.Equal(t, fmt.Sprint(len(waits)), q.Get("cursor"))
			}
			waits = append(waits, q.Get("wait_seconds"))
			_, _ = fmt.Fprintf(w, `{"messages":[],"count":0,"next_cursor":"%d","not_live_source_ids":[2]}`, len(waits))
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)
	client, err := daemonclient.New(daemonclient.Config{URL: server.URL, AllowInsecure: true, RequestMode: daemonclient.RequestModeCLI})
	require.NoError(t, err)
	require.Zero(t, client.Timeout())
	backend := &daemonMCPOperations{client: client, supported: []string{mcpserver.ToolAwaitMessage}}
	result, err := backend.ExecuteOperation(t.Context(), mcpserver.ToolAwaitMessage, map[string]any{"timeout_seconds": 45})
	require.NoError(t, err)
	assert.Equal(t, []string{"20", "20", "5"}, waits)
	assert.Equal(t, mcpserver.AwaitMessageResult{Status: "timeout", Cursor: "3", NotLiveSourceIDs: []int64{2}}, operationOutput[mcpserver.AwaitMessageResult](t, result))
}

func TestAwaitMessageDeletedReply(t *testing.T) {
	var paths []string
	client := newMCPDaemonClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		paths = append(paths, r.URL.Path)
		switch r.URL.Path {
		case "/api/v1/health":
			_, _ = fmt.Fprint(w, `{"status":"ok","api_schema_version":"5.135.0"}`)
		case "/api/v1/messages/1", "/api/v1/messages/3":
			_, _ = fmt.Fprint(w, `{"body":"reply","attachments":[]}`)
		case "/api/v1/messages/2":
			w.WriteHeader(404)
			_, _ = fmt.Fprint(w, `{"error":"not_found"}`)
		case "/api/v1/messages/changes":
			assert.Equal(t, "1", r.URL.Query().Get("reply_to_message_id"))
			assert.Equal(t, "7", r.URL.Query().Get("person_id"))
			if r.URL.Query().Get("cursor") == "second" {
				_, _ = fmt.Fprint(w, `{"messages":[{"id":3}],"next_cursor":"third"}`)
			} else {
				assert.Equal(t, "previous", r.URL.Query().Get("cursor"))
				_, _ = fmt.Fprint(w, `{"messages":[{"id":2}],"next_cursor":"second"}`)
			}
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
		}
	})
	backend := &daemonMCPOperations{client: client, supported: []string{mcpserver.ToolAwaitMessage}}
	result, err := backend.ExecuteOperation(t.Context(), mcpserver.ToolAwaitMessage, map[string]any{"cursor": "previous", "reply_to_message_id": 1, "person_id": 7})
	require.NoError(t, err)
	out := operationOutput[mcpserver.AwaitMessageResult](t, result)
	require.NotNil(t, out.Message)
	assert.Equal(t, "reply", out.Message.Body)
	assert.Equal(t, "third", out.Cursor)
	require.Len(t, paths, 6)
	assert.Equal(t, "/api/v1/messages/1", paths[1])
}

func TestAwaitMessageOldDaemon(t *testing.T) {
	client := newMCPDaemonClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/v1/health", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"status":"ok","api_schema_version":"5.116.0"}`)
	})
	backend := &daemonMCPOperations{client: client, supported: []string{mcpserver.ToolAwaitMessage}}
	for _, timeout := range []int{0, 61, 30} {
		result, err := backend.ExecuteOperation(t.Context(), mcpserver.ToolAwaitMessage, map[string]any{"timeout_seconds": timeout})
		require.NoError(t, err)
		if timeout == 30 {
			assert.Equal(t, operationFailure("operation_not_supported", false), result)
		} else {
			assert.Equal(t, operationFailure(invalidArguments, false), result)
		}
	}
}
