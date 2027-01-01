package mcp

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
)

type personExportTestBackend struct {
	calls atomic.Int32
}

func (b *personExportTestBackend) ExecuteOperation(context.Context, string, map[string]any) (*OperationResult, error) {
	b.calls.Add(1)
	return &OperationResult{Output: PersonExport{JSONL: "synthetic\n"}}, nil
}
func (b *personExportTestBackend) OperationDisclosure(context.Context, string, map[string]any) (string, error) {
	return "", nil
}

func TestPersonExportReadWithoutWriteOptIn(t *testing.T) {
	assertions := assert.New(t)
	backend := &personExportTestBackend{}
	opts := ServeOptions{Operations: backend, OperationCapabilities: []string{"export_person_messages"}}
	tools := toolsByName(t, rawListTools(t, opts, false))
	assertions.Contains(tools, "export_person_messages")
	args := map[string]any{
		"person_id": 1,
		"start":     "2026-07-20T00:00:00Z",
		"end":       "2026-07-21T00:00:00Z",
	}
	call := func() rawRPCResponse {
		return rawModernCall(t, opts, HTTPOptions{}, "tools/call", map[string]any{
			"name":      "export_person_messages",
			"arguments": args,
		})
	}
	assertions.Equal(map[string]any{"jsonl": "synthetic\n"}, call().Result["structuredContent"])
	for _, filter := range []string{"sources", "message_types"} {
		for _, blank := range []string{"", " "} {
			args[filter] = []string{blank}
			assertions.Equal(true, call().Result["isError"], "%s: %q", filter, blank)
		}
		delete(args, filter)
	}
	assertions.Equal(int32(1), backend.calls.Load())
}
