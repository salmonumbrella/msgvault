package mcp

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/query/querytest"
)

func TestFindWhoKnowsOwnerOnly(t *testing.T) {
	opts := ServeOptions{Engine: &querytest.MockEngine{}, WhoKnowsBackend: struct{ WhoKnowsBackend }{}}
	assert.Contains(t, toolsByName(t, rawListTools(t, opts, false)), ToolFindWhoKnows)
	opts.DelegatedOnly = true
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolFindWhoKnows)
	session := task5ConnectClient(t, opts, false)
	_, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolFindWhoKnows, Arguments: map[string]any{"topic": "orchids"}})
	assert.ErrorContains(t, err, "unknown tool")
}

func callWhoKnows(t *testing.T, status int, body string) *sdkmcp.CallToolResult {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	client, err := daemonclient.New(daemonclient.Config{URL: srv.URL, AllowInsecure: true})
	require.NoError(t, err)
	session := task5ConnectClient(t, ServeOptions{Engine: &querytest.MockEngine{}, WhoKnowsBackend: client}, false)
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolFindWhoKnows, Arguments: map[string]any{"topic": "orchids"}})
	require.NoError(t, err)
	return result
}

func TestFindWhoKnowsIgnoresNewDaemonFields(t *testing.T) {
	result := callWhoKnows(t, http.StatusOK, `{"topic":"orchids","people":[],"unsaved_contacts":[],"limits":[],"new_field":true}`)
	require.False(t, result.IsError, "%+v", result.Content)
	assert.Equal(t, map[string]any{"topic": "orchids", "people": []any{}, "unsaved_contacts": []any{}, "limits": []any{}}, result.StructuredContent)
}

func TestFindWhoKnowsErrors(t *testing.T) {
	result := callWhoKnows(t, http.StatusBadRequest, `{"error":"invalid_parameter","message":"topic must be plain words"}`)
	require.True(t, result.IsError)
	require.Len(t, result.Content, 1)
	content, ok := result.Content[0].(*sdkmcp.TextContent)
	require.True(t, ok)
	assert.Equal(t, "API error (400): topic must be plain words", content.Text)
}
