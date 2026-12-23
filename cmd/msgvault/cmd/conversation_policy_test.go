package cmd

import (
	"bytes"
	"context"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestPolicyListReportsEnforcedState(t *testing.T) {
	assertions, requirements := assert.New(t), require.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("beeper", "policy-cli-account")
	requirements.NoError(err)
	_, err = st.EnsureConversation(t.Context(), source.ID, "room", "Synthetic room")
	requirements.NoError(err)
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	cfg.ConversationPolicy.Overrides = []conversationpolicy.Override{{SourceType: "beeper", SourceIdentifier: "policy-cli-account", ConversationID: "room", Tier: conversationpolicy.Full}}
	var readOpens, writeOpens int
	deps := conversationPolicyDeps{
		openReadOnly: func(context.Context) (*store.Store, func(), error) {
			readOpens++
			return st, func() {}, nil
		},
		open: func(context.Context) (*store.Store, func(), error) {
			writeOpens++
			return st, func() {}, nil
		},
		config: func(context.Context) *config.Config { return cfg },
	}
	run := func(args ...string) (string, error) {
		readOpens, writeOpens = 0, 0
		cmd := newPolicyLocalCmd(deps)
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(testInvocationContext(t.Context(), cfg, invocationOptions{}))
		if err == nil {
			if args[0] == "list" {
				assertions.Equal(1, readOpens)
				assertions.Equal(0, writeOpens)
			} else {
				assertions.Equal(0, readOpens)
				assertions.Equal(1, writeOpens)
			}
		}
		return out.String(), err
	}
	_, err = run("set", "1", "no-such-room", "cold")
	requirements.EqualError(err, `source 1 has no room with ID "no-such-room"`)
	assertions.Equal(4, ExitCode(err))
	assertions.Contains(classifyCLIError(nil, err).Hint, "msgvault policy list")
	_, err = run("reset", "2", "room")
	requirements.EqualError(err, `source 2 has no room with ID "room"`)
	assertions.Equal(4, ExitCode(err))
	out, err := run("set", "1", "room", "cold")
	requirements.NoError(err)
	assertions.Contains(out, "enforced")
	out, err = run("list")
	requirements.NoError(err)
	assertions.Contains(out, `"effective_tier":"cold"`)
	assertions.Contains(out, `"staged":false`)
	assertions.Contains(out, `"selected_override":"cold"`)
	assertions.Contains(out, `"override_origin":"cli"`)
	_, err = run("set", "1", "room", "stub")
	requirements.ErrorContains(err, "not enabled")
	_, err = run("set", "1", "room", "unknown")
	requirements.ErrorContains(err, "invalid conversation tier")
	_, err = run("reset", "1", "room")
	requirements.NoError(err)
	out, err = run("list")
	requirements.NoError(err)
	assertions.Contains(out, `"selected_override":"full"`)
	assertions.Contains(out, `"override_origin":"config"`)
	_, err = run("set", "--", "-1", "room", "cold")
	requirements.ErrorContains(err, "SOURCE_ID must be a positive integer")
}

func TestPolicyCommandRoutesToDaemon(t *testing.T) {
	assertions := assert.New(t)
	server, requests := newDaemonCLIRunnerTestServer(t, func(req daemonCLIRunTestRequest) {
		assertions.Equal([]string{"policy", "set", "1", "room", "cold"}, req.Args)
	}, `{"type":"complete"}`)
	ctx := configureRemoteDaemonForTest(t, server.URL)
	cmd := &cobra.Command{Use: "msgvault"}
	cmd.AddCommand(newPolicyCmd())
	cmd.SetArgs([]string{"policy", "set", "1", "room", "cold"})
	require.NoError(t, cmd.ExecuteContext(ctx))
	assertions.Equal(1, int(requests.Load()))
}

func TestPolicyInvalidValuesStayLocal(t *testing.T) {
	server, requests := newDaemonCLIRunnerTestServer(t, nil, `{"type":"complete"}`)
	ctx := configureRemoteDaemonForTest(t, server.URL)
	for _, args := range [][]string{
		{"set", "1", "room", "COLD"},
		{"set", "1", "room", "stub"},
		{"reset", "bad", "room"},
	} {
		cmd := newPolicyCmd()
		cmd.SetArgs(args)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		err := cmd.ExecuteContext(ctx)
		assert.Equal(t, 3, ExitCode(err), args)
		if args[len(args)-1] == "COLD" {
			assert.ErrorContains(t, err, "want full or cold")
		}
	}
	assert.Zero(t, requests.Load())
}

func TestPolicyMissingRoomThroughDaemon(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome bool
		exit    int
	}{
		{"current daemon", true, 4},
		{"older daemon", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := []string{`{"type":"stderr","data":"Error: missing room\n"}`}
			if tc.outcome {
				events = append(events, `{"type":"outcome","data":"policy_room_not_found"}`)
			}
			events = append(events, `{"type":"error","error":"`+cliSubprocessExitSentinel+`"}`)
			server, _ := newDaemonCLIRunnerTestServer(t, nil, events...)
			cmd := &cobra.Command{Use: "msgvault", SilenceUsage: true}
			cmd.AddCommand(newPolicyCmd())
			cmd.SetArgs([]string{"policy", "reset", "1", "missing"})
			var stderr bytes.Buffer
			cmd.SetErr(&stderr)
			err := cmd.ExecuteContext(configureRemoteDaemonForTest(t, server.URL))
			require.ErrorIs(t, err, errCLISubprocessProxied)
			assert.Equal(t, tc.exit, ExitCode(err))
			assert.Equal(t, "Error: missing room\n", stderr.String())
		})
	}
}
