package cmd

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emailtags"
)

type cliTagsBackend struct {
	cliMessageTarget

	calls   int
	id      int64
	change  *emailtags.MessageTagChange
	mailbox string
	fail    bool
}

func (b *cliTagsBackend) MessageTags(ctx context.Context, id int64, change *emailtags.MessageTagChange, mailbox string) (*emailtags.MessageTagResult, error) {
	b.calls++
	b.id = id
	b.change = change
	b.mailbox = mailbox
	result := &emailtags.MessageTagResult{MessageID: id, Provider: "imap", Tags: []string{"Next"}, DryRun: change != nil && change.DryRun, Verified: change == nil || !change.DryRun}
	if b.fail {
		return result, emailtags.Failure("remote_unknown", "Read tags before retrying", result, nil)
	}
	return result, nil
}
func TestMessageTagsCommandReadEditAndPartialJSON(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	backend := &cliTagsBackend{}
	run := func(args ...string) (string, error) {
		cmd := newMessageTagsCommand(backend)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.Execute()
		return out.String(), err
	}
	_, err := run("7", "--mailbox", "INBOX")
	require.NoError(err)
	assert.Nil(backend.change)
	assert.Equal("INBOX", backend.mailbox)
	out, err := run("7", "--add", "Next", "--remove", "Old", "--dry-run", "--action-key", "retry-key", "--json")
	require.NoError(err)
	require.NotNil(backend.change)
	assert.True(backend.change.DryRun)
	assert.Equal("retry-key", backend.change.ActionKey)
	assert.Contains(out, `"dry_run":true`)
	before := backend.calls
	for _, args := range [][]string{{"0"}, {"7", "--dry-run"}} {
		_, err := run(args...)
		require.Error(err)
	}
	assert.Equal(before, backend.calls)
	backend.fail = true
	out, err = run("7", "--add", "Next")
	require.Error(err)
	assert.Contains(out, "Last observed tags: Next")
	out, err = run("7", "--add", "Next", "--json")
	require.Error(err)
	assert.Contains(out, `"error":"remote_unknown"`)
	assert.Contains(out, `"result"`)
}

func TestWriteMessageTagJSONReceiptWithoutResult(t *testing.T) {
	failure := emailtags.Failure("remote_unknown", "Retry this action key", nil, nil)
	failure.Receipt = &emailtags.Receipt{ActionKey: "retry-key", Status: "unknown", Attempts: 1}
	command := newMessageTagsCommand(&cliTagsBackend{})
	var output bytes.Buffer
	command.SetOut(&output)
	require.NoError(t, writeMessageTagJSON(command, nil, failure, nil, "write JSON"))
	assert.Contains(t, output.String(), `"receipt":{"action_key":"retry-key"`)
	assert.NotContains(t, output.String(), `"result"`)
}

func TestMessageTagsChatHasNoGeneratedKey(t *testing.T) {
	backend := &cliTagsBackend{}
	backend.chat = true
	cmd := newMessageTagsCommand(backend)
	var stderr bytes.Buffer
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"7", "--add", "Next"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	require.NotNil(t, backend.change)
	assert.Empty(t, backend.change.ActionKey)
	assert.Empty(t, stderr.String())
}

func TestMessageTagsLookupFailureDefersActionKey(t *testing.T) {
	backend := &cliTagsBackend{}
	backend.lookupErr = errors.New("message.read denied")
	cmd := newMessageTagsCommand(backend)
	var stderr bytes.Buffer
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"7", "--add", "Next"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	require.NotNil(t, backend.change)
	assert.Empty(t, backend.change.ActionKey)
	assert.Empty(t, stderr.String())
}

func TestMessageTagsActionKeyWriteFailure(t *testing.T) {
	backend := &cliTagsBackend{}
	cmd := newMessageTagsCommand(backend)
	want := errors.New("stderr unavailable")
	cmd.SetErr(credentialsTestErrorWriter{err: want})
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"7", "--add", "Next"})
	require.Same(t, want, cmd.ExecuteContext(t.Context()))
	assert.Zero(t, backend.calls)
}

func TestMessageTagsGeneratedActionKey(t *testing.T) {
	backend := &cliTagsBackend{}
	cmd := newMessageTagsCommand(backend)
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"7", "--add", "Next", "--json"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	require.NotEmpty(t, backend.change.ActionKey)
	assert.Equal(t, "action key: "+backend.change.ActionKey+"\n", stderr.String())
	assert.NotContains(t, out.String(), "action key:")
}
