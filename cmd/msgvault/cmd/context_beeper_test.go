package cmd

import (
	"bytes"
	"encoding/json/v2"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/beeper"
)

func TestSyncBeeperContextUsesDaemon(t *testing.T) {
	server, requests := newDaemonCLIRunnerTestServer(t, func(req daemonCLIRunTestRequest) {
		assert.Equal(t, []string{"sync-beeper", "context", "--json", "42"}, req.Args)
		assert.False(t, attachmentProducingCommand(req.Args))
	}, `{"type":"stdout","data":"{\"anchor_changed\":true}\n"}`, `{"type":"complete"}`)
	ctx := configureRemoteDaemonForTest(t, server.URL)
	var out bytes.Buffer
	run := func(id string) error {
		root := &cobra.Command{Use: "msgvault"}
		root.AddCommand(newSyncBeeperCmd())
		root.SetContext(ctx)
		root.SetOut(&out)
		root.SetErr(&out)
		root.SetArgs([]string{"sync-beeper", "context", id, "--json"})
		return root.Execute()
	}
	for _, bad := range []string{"0", "1.5", "room", "9223372036854775808"} {
		require.Error(t, run(bad))
	}
	assert.Zero(t, requests.Load())
	out.Reset()
	require.NoError(t, run("42"))
	assert.Equal(t, 1, int(requests.Load()))
	assert.Contains(t, out.String(), `"anchor_changed":true`)
}

func TestSyncBeeperContextOutput(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	r := &beeper.ContextReport{CheckedAt: now, AnchorChanged: true, BeforeGap: "unknown", AfterGap: "unknown", Messages: []beeper.ContextMessage{
		{ID: 42, Timestamp: now, Position: "anchor", Snippet: "question", MissingParent: true},
		{ID: 43, Timestamp: now, Position: "after", Snippet: "later"},
		{ID: 44, Timestamp: now, Position: "after", Snippet: "answer", RepliesToAnchor: true},
	}}
	var out bytes.Buffer
	require.NoError(t, writeBeeperContext(&out, r, false))
	assert.Equal(t, `Checked 2026-01-02T03:04:05Z  Anchor changed: true
Before: unknown
After: unknown
42  2026-01-02T03:04:05Z  anchor [missing parent]  question
43  2026-01-02T03:04:05Z  after  later
44  2026-01-02T03:04:05Z  after [reply to anchor]  answer
`, out.String())
	out.Reset()
	require.NoError(t, writeBeeperContext(&out, r, true))
	var decoded beeper.ContextReport
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	assert.Equal(t, *r, decoded)
}
