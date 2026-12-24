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

func TestFindWhoKnowsIgnoresNewDaemonFields(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"topic":"orchids","people":[],"unsaved_contacts":[],"limits":[],"new_field":true}`)
	}))
	t.Cleanup(srv.Close)
	client, err := daemonclient.New(daemonclient.Config{URL: srv.URL, AllowInsecure: true})
	require.NoError(t, err)
	session := task5ConnectClient(t, ServeOptions{Engine: &querytest.MockEngine{}, WhoKnowsBackend: client}, false)
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: ToolFindWhoKnows, Arguments: map[string]any{"topic": "orchids"}})
	require.NoError(t, err)
	require.False(t, result.IsError, "%+v", result.Content)
	assert.Equal(t, map[string]any{"topic": "orchids", "people": []any{}, "unsaved_contacts": []any{}, "limits": []any{}}, result.StructuredContent)
}
