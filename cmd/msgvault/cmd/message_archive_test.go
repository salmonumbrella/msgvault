package cmd

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emailtags"
)

type cliArchiveBackend struct {
	id      int64
	change  emailtags.ArchiveChange
	failure error
}

func (b *cliArchiveBackend) ArchiveMessage(_ context.Context, id int64, change emailtags.ArchiveChange) (*emailtags.ArchiveResult, error) {
	b.id, b.change = id, change
	if b.failure != nil {
		return nil, b.failure
	}
	result := &emailtags.ArchiveResult{MessageID: id, Archived: *change.Archived, Changed: true, DryRun: change.DryRun}
	if !change.DryRun {
		result.Receipt = &emailtags.Receipt{Key: "generated-archive", Status: emailtags.Applied}
		if change.WholeChat {
			result.ChatID = "chat"
		}
	}
	return result, nil
}
func TestArchiveMessageCommands(t *testing.T) {
	assertionsForTest := assert.New(t)
	requirementsForTest := require.New(t)
	for _, archived := range []bool{true, false} {
		backend := &cliArchiveBackend{}
		command := newMessageArchiveCommand(archived, backend)
		var output bytes.Buffer
		command.SetOut(&output)
		command.SetArgs([]string{"--message", "7", "--action-key="})
		requirementsForTest.ErrorContains(command.ExecuteContext(t.Context()), "action_key")
		assertionsForTest.Zero(backend.id)
		command = newMessageArchiveCommand(archived, backend)
		command.SetOut(&output)
		command.SetArgs([]string{"--message", "7", "--dry-run", "--whole-chat", "--json"})
		requirementsForTest.NoError(command.ExecuteContext(t.Context()))
		assertionsForTest.Equal(int64(7), backend.id)
		assertionsForTest.Equal(archived, *backend.change.Archived)
		assertionsForTest.True(backend.change.DryRun)
		assertionsForTest.True(backend.change.WholeChat)
		assertionsForTest.Contains(output.String(), `"dry_run":true`)
	}
	for _, args := range [][]string{{"--message", "0"}} {
		backend := &cliArchiveBackend{}
		command := newMessageArchiveCommand(true, backend)
		command.SetArgs(args)
		command.SetOut(&bytes.Buffer{})
		command.SetErr(&bytes.Buffer{})
		requirementsForTest.Error(command.ExecuteContext(t.Context()))
		assertionsForTest.Zero(backend.id)
	}

	failure := emailtags.Failure("remote_unknown", "Read current tags", &emailtags.MessageTagResult{Provider: "gmail", Tags: []string{"UNREAD"}}, nil)
	failure.Receipt = &emailtags.Receipt{Key: "step", Status: emailtags.Unknown}
	backend := &cliArchiveBackend{failure: failure}
	command := newMessageArchiveCommand(true, backend)
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{"--message", "7", "--json", "--action-key", "step"})
	requirementsForTest.ErrorIs(command.ExecuteContext(t.Context()), failure)
	assertionsForTest.Contains(output.String(), `"error":"remote_unknown"`)
	assertionsForTest.Contains(output.String(), `"tags":["UNREAD"]`)
	assertionsForTest.Contains(output.String(), `"action_key":"step"`)
	assertionsForTest.Equal("step", backend.change.ActionKey)
}

func TestArchiveCommandReceipts(t *testing.T) {
	for _, archived := range []bool{true, false} {
		for _, args := range [][]string{{"--message", "7"}, {"--message", "7", "--whole-chat"}} {
			command := newMessageArchiveCommand(archived, &cliArchiveBackend{})
			var output bytes.Buffer
			command.SetOut(&output)
			command.SetArgs(args)
			require.NoError(t, command.ExecuteContext(t.Context()))
			assert.Contains(t, output.String(), `"generated-archive"`)
			assert.Contains(t, output.String(), "applied")
		}
	}

	failure := emailtags.Failure("remote_unknown", "Check provider state", nil, nil)
	failure.Receipt = &emailtags.Receipt{Key: "step\n\x1b[31m", Status: emailtags.Unknown}
	command := newMessageArchiveCommand(true, &cliArchiveBackend{failure: failure})
	var stderr bytes.Buffer
	command.SetErr(&stderr)
	command.SilenceUsage = true
	command.SetArgs([]string{"--message", "7", "--action-key", failure.Receipt.Key})
	require.ErrorIs(t, command.ExecuteContext(t.Context()), failure)
	assert.Contains(t, stderr.String(), `"step\n\x1b[31m"`)
	assert.NotContains(t, stderr.String(), "\x1b")
	assert.Regexp(t, `\bunknown\b`, stderr.String())
}
