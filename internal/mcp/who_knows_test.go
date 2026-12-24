package mcp

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query/querytest"
)

func TestFindWhoKnowsOwnerOnly(t *testing.T) {
	opts := ServeOptions{Engine: &querytest.MockEngine{}, WhoKnowsBackend: struct{ WhoKnowsBackend }{}}
	assert.Contains(t, toolsByName(t, rawListTools(t, opts, false)), ToolFindWhoKnows)
	opts.DelegatedOnly = true
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolFindWhoKnows)
	h := &handlers{delegatedOnly: true, whoKnows: opts.WhoKnowsBackend}
	denied, err := h.findWhoKnows(t.Context(), toolRequest{arguments: map[string]any{"topic": "orchids"}})
	require.NoError(t, err)
	assert.True(t, denied.isError)
}
