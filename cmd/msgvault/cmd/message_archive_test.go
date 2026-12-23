package cmd

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
)

type cliArchiveBackend struct {
	cliMessageTarget

	id      int64
	change  emailtags.ArchiveChange
	failure error
}

type cliMessageTarget struct {
	chat      bool
	lookupErr error
}

func (b *cliMessageTarget) GetMessageContext(context.Context, int64) (*store.APIMessage, error) {
	if b.chat {
		return &store.APIMessage{MessageType: "chat"}, nil
	}
	return &store.APIMessage{MessageType: keyEmail}, b.lookupErr
}

func TestMessageArchiveChatWithoutWholeChat(t *testing.T) {
	backend := &cliArchiveBackend{failure: emailtags.Failure("invalid_request", "Beeper archives entire chats; set whole_chat=true", nil, nil)}
	backend.chat = true
	cmd := newMessageArchiveCommand(true, backend)
	var stderr bytes.Buffer
	cmd.SetErr(&stderr)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"--message", "7"})
	require.ErrorContains(t, cmd.ExecuteContext(t.Context()), "whole_chat=true")
	assert.Empty(t, backend.change.ActionKey)
	assert.NotContains(t, stderr.String(), "action key:")
}

func (b *cliArchiveBackend) ArchiveMessage(_ context.Context, id int64, change emailtags.ArchiveChange) (*emailtags.ArchiveResult, error) {
	b.id, b.change = id, change
	if b.failure != nil {
		return nil, b.failure
	}
	return &emailtags.ArchiveResult{MessageID: id, Archived: *change.Archived, Changed: true, DryRun: change.DryRun}, nil
}
func TestArchiveMessageCommands(t *testing.T) {
	assertionsForTest := assert.New(t)
	requirementsForTest := require.New(t)
	for _, archived := range []bool{true, false} {
		backend := &cliArchiveBackend{}
		command := newMessageArchiveCommand(archived, backend)
		var output bytes.Buffer
		command.SetOut(&output)
		command.SetArgs([]string{"--message", "7", "--dry-run", "--whole-chat", "--action-key", "retry-key", "--json"})
		requirementsForTest.NoError(command.ExecuteContext(t.Context()))
		assertionsForTest.Equal(int64(7), backend.id)
		assertionsForTest.Equal(archived, *backend.change.Archived)
		assertionsForTest.True(backend.change.DryRun)
		assertionsForTest.Equal("retry-key", backend.change.ActionKey)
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
	backend := &cliArchiveBackend{failure: failure}
	command := newMessageArchiveCommand(true, backend)
	var output bytes.Buffer
	command.SetOut(&output)
	command.SetErr(&bytes.Buffer{})
	command.SetArgs([]string{"--message", "7", "--json"})
	requirementsForTest.ErrorIs(command.ExecuteContext(t.Context()), failure)
	assertionsForTest.Contains(output.String(), `"error":"remote_unknown"`)
	assertionsForTest.Contains(output.String(), `"tags":["UNREAD"]`)
}

func TestMessageArchiveGeneratedActionKey(t *testing.T) {
	backend := &cliArchiveBackend{}
	cmd := newMessageArchiveCommand(true, backend)
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--message", "7", "--json"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	require.NotEmpty(t, backend.change.ActionKey)
	assert.Equal(t, "action key: "+backend.change.ActionKey+"\n", stderr.String())
	assert.NotContains(t, out.String(), "action key:")
}
