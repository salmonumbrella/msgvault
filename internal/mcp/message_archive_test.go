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
	read    emailtags.ReadChange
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
	backend.failure = emailtags.Failure("archive_unsupported", "Gmail only", nil, nil)
	result = rawCallTool(t, opts, ToolArchiveMessage, map[string]any{"message_id": float64(7), "archived": true})
	assert.Equal(t, "archive_unsupported", toolStructuredContent(t, result)["error"])
	opts.DelegatedOnly = true
	opts.GrantPermissions = []string{"message.read"}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, true)), ToolArchiveMessage)
	opts.GrantPermissions = []string{"message.archive"}
	require.Contains(t, toolsByName(t, rawListTools(t, opts, true)), ToolArchiveMessage)
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolArchiveMessage)
}

func (b *archiveToolBackend) MarkMessageRead(_ context.Context, id int64, change emailtags.ReadChange) (*emailtags.ReadResult, error) {
	b.read = change
	if b.failure != nil {
		return nil, b.failure
	}
	return &emailtags.ReadResult{MessageID: id, Changed: true, DryRun: change.DryRun}, nil
}
func TestMarkMessageReadToolPolicyAndArguments(t *testing.T) {
	backend := &archiveToolBackend{}
	opts := ServeOptions{Engine: &querytest.MockEngine{}, MessageArchive: backend}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolMarkMessageRead)
	require.Contains(t, toolsByName(t, rawListTools(t, opts, true)), ToolMarkMessageRead)
	result := rawCallTool(t, opts, ToolMarkMessageRead, map[string]any{"message_id": float64(7), "read": true, "dry_run": true, "all": true})
	require.NotEqual(t, true, result["isError"])
	require.NotNil(t, backend.read.Read)
	assert.True(t, *backend.read.Read)
	assert.True(t, backend.read.DryRun)
	assert.True(t, backend.read.All)
	result = rawCallTool(t, opts, ToolMarkMessageRead, map[string]any{"message_id": float64(7)})
	assert.Equal(t, true, result["isError"])
	backend.failure = emailtags.Failure("state_unsupported", "Unsupported chat", nil, nil)
	result = rawCallTool(t, opts, ToolMarkMessageRead, map[string]any{"message_id": float64(7), "read": true})
	assert.Equal(t, "state_unsupported", toolStructuredContent(t, result)["error"])
	opts.DelegatedOnly = true
	opts.GrantPermissions = []string{"message.read"}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, true)), ToolMarkMessageRead)
	opts.GrantPermissions = []string{"message.mark_read"}
	require.Contains(t, toolsByName(t, rawListTools(t, opts, true)), ToolMarkMessageRead)
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolMarkMessageRead)
}
