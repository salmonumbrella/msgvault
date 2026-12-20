package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/query/querytest"
)

type archiveToolBackend struct {
	change  emailtags.ArchiveChange
	failure error
}

func (b *archiveToolBackend) ArchiveMessage(_ context.Context, id int64, change emailtags.ArchiveChange) (*emailtags.ArchiveResult, error) {
	b.change = change
	if b.failure != nil {
		return nil, b.failure
	}
	return &emailtags.ArchiveResult{MessageID: id, Archived: *change.Archived, Changed: true, DryRun: change.DryRun}, nil
}
func TestArchiveMessageToolPolicyAndArguments(t *testing.T) {
	backend := &archiveToolBackend{}
	opts := ServeOptions{Engine: &querytest.MockEngine{}, MessageArchive: backend}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolArchiveMessage)
	require.Contains(t, toolsByName(t, rawListTools(t, opts, true)), ToolArchiveMessage)
	result := rawCallTool(t, opts, ToolArchiveMessage, map[string]any{"message_id": float64(7), "archived": false, "dry_run": true, "whole_chat": true})
	require.NotEqual(t, true, result["isError"])
	require.NotNil(t, backend.change.Archived)
	assert.False(t, *backend.change.Archived)
	assert.True(t, backend.change.DryRun)
	assert.True(t, backend.change.WholeChat)
	result = rawCallTool(t, opts, ToolArchiveMessage, map[string]any{"message_id": float64(7)})
	assert.Equal(t, true, result["isError"])
	result = rawCallTool(t, opts, ToolArchiveMessage, map[string]any{"message_id": float64(7), "archived": true, "action_key": ""})
	assert.Equal(t, true, result["isError"])
	assert.True(t, backend.change.DryRun)
	failure := emailtags.Failure("archive_unsupported", "Gmail only", nil, nil)
	failure.Receipt = &emailtags.Receipt{Action: emailtags.Action{Key: "step"}, Status: emailtags.Failed}
	backend.failure = failure
	result = rawCallTool(t, opts, ToolArchiveMessage, map[string]any{"message_id": float64(7), "archived": true, "action_key": "step"})
	assert.Equal(t, "step", backend.change.ActionKey)
	assert.Contains(t, toolStructuredContent(t, result), "receipt")
	assert.Equal(t, "archive_unsupported", toolStructuredContent(t, result)["error"])
	opts.DelegatedOnly = true
	opts.GrantPermissions = []string{"message.read"}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, true)), ToolArchiveMessage)
	opts.GrantPermissions = []string{"message.archive"}
	require.Contains(t, toolsByName(t, rawListTools(t, opts, true)), ToolArchiveMessage)
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolArchiveMessage)
}

type actionToolBackend struct{ query emailtags.ActionQuery }

func (b *actionToolBackend) ListProviderActions(_ context.Context, q emailtags.ActionQuery) (*emailtags.ActionList, error) {
	b.query = q
	return &emailtags.ActionList{Actions: []emailtags.Receipt{{Action: emailtags.Action{Key: "step", MessageID: 9, Kind: "archive"}, Status: emailtags.Failed, Attempts: 2}}}, nil
}

func TestProviderActionTool(t *testing.T) {
	b := &actionToolBackend{}
	opts := ServeOptions{Engine: &querytest.MockEngine{}, ProviderActions: b, DelegatedOnly: true, GrantPermissions: []string{"message.read"}}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolListProviderActions)
	opts.GrantPermissions = []string{"message.archive"}
	tools := toolsByName(t, rawListTools(t, opts, false))
	require.Contains(t, tools, ToolListProviderActions)
	assert.Equal(t, true, toolReadOnlyHint(t, tools[ToolListProviderActions]))
	result := rawCallTool(t, opts, ToolListProviderActions, map[string]any{"message_id": float64(9), "failed": true, "limit": float64(2), "offset": float64(1)})
	require.NotEqual(t, true, result["isError"], "%v", result)
	assert.Equal(t, emailtags.ActionQuery{MessageID: 9, Failed: true, Limit: 2, Offset: 1}, b.query)
	data := toolStructuredContent(t, result)
	require.Len(t, data["actions"], 1)
	assert.Contains(t, data["actions"].([]any)[0], "action_key")
}
