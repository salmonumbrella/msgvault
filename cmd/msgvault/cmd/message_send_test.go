package cmd

import (
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each row is valid until one flag is duplicated or a numeric ID is replaced.
var sendFlagCases = [][]string{
	{"--account=work", "--to=chat", "--body=hi", "--file=example.txt", "--reply-to=1", "--json"},
	{"--source-id=1", "--operation-id=id", "--draft-id=d", "--revision=1"},
	{"--source-id=1", "--operation-id=id", "--status-only"},
	{"--source-id=1", "--operation-id=id", "--reconcile=sent"},
}

func duplicateSendFlag(flag string) string {
	name, _, _ := strings.Cut(flag, "=")
	switch name {
	case "--status-only":
		return name
	case "--json":
		return name + "=false"
	case "--reconcile":
		return name + "=not-sent"
	default:
		return name + "=2"
	}
}

func invalidSendIDArgs(check func([]string)) {
	for _, args := range sendFlagCases[:2] {
		for i, flag := range args {
			name, _, _ := strings.Cut(flag, "=")
			if name != "--source-id" && name != "--revision" && name != "--reply-to" {
				continue
			}
			for _, value := range []string{"0", "-1", "+1", "0x10", "1_0", "9223372036854775808"} {
				bad := slices.Clone(args)
				bad[i] = name + "=" + value
				check(bad)
			}
		}
	}
}

func TestMessageSendRejectsDuplicateFlags(t *testing.T) {
	for _, args := range sendFlagCases {
		require.NoError(t, newMessageSendCommand().ParseFlags(args))
		for _, flag := range args {
			err := newMessageSendCommand().ParseFlags(append(args, duplicateSendFlag(flag)))
			require.ErrorContains(t, err, "more than once", flag)
		}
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
	invalidSendIDArgs(func(args []string) {
		require.ErrorContains(t, newMessageSendCommand().ParseFlags(args), "positive decimal integer", args)
	})
}
