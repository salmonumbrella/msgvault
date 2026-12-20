package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMessageSendRejectsDuplicateFlags(t *testing.T) {
	for _, name := range []string{"account", "source-id", "operation-id", "draft-id", "revision", "to", "body", "file", "reply-to", "reconcile", "status-only", "json"} {
		t.Run(name, func(t *testing.T) {
			args := []string{"--" + name + "=1", "--" + name, "2"}
			if name == "status-only" || name == "json" {
				args = []string{"--" + name, "--" + name + "=false"}
			}
			if name == "reconcile" {
				args = []string{"--reconcile=sent", "--reconcile=not-sent"}
			}
			err := newMessageSendCommand().ParseFlags(args)
			require.ErrorContains(t, err, "more than once")
			_, err = parseMessageSendArgs(append([]string{"message", "send"}, args...))
			assertBeeperDraftCode(t, err, "invalid_args")
		})
	}
}

func TestMessageSendDecimalIDs(t *testing.T) {
	for _, flags := range [][]string{
		{"--source-id", "010", "--to", "chat", "--body", "hello", "--reply-to=010"},
		{"--source-id=010", "--draft-id=d", "--revision", "010", "--operation-id=o"},
	} {
		root := &cobra.Command{Use: "msgvault"}
		message := &cobra.Command{Use: "message"}
		cmd := newMessageSendCommand()
		root.AddCommand(message)
		message.AddCommand(cmd)
		require.NoError(t, cmd.ParseFlags(flags))
		args, err := daemonCLIArgsFromCobra(cmd, nil)
		require.NoError(t, err)
		got, err := parseMessageSendArgs(args)
		require.NoError(t, err)
		direct, err := parseMessageSendArgs(append([]string{"message", "send"}, flags...))
		require.NoError(t, err)
		assert.Equal(t, direct, got)
		assert.Equal(t, int64(10), got.SourceID)
		if got.DraftID != "" {
			assert.Equal(t, int64(10), got.Revision)
		} else {
			assert.Equal(t, int64(10), got.ReplyTo)
		}
	}
	for _, name := range []string{"source-id", "revision", "reply-to"} {
		for _, value := range []string{"0", "-1", "+1", "0x10", "1_0", "9223372036854775808"} {
			flag := "--" + name + "=" + value
			require.ErrorContains(t, newMessageSendCommand().ParseFlags([]string{flag}), "positive decimal integer", flag)
			_, err := parseMessageSendArgs([]string{"message", "send", flag})
			assertBeeperDraftCode(t, err, "invalid_args")
		}
	}
}
