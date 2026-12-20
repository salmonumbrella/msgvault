package daemonclient

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIdentifierDetailAdapters(t *testing.T) {
	c := newGeneratedClientAdapterStore(t, func(w http.ResponseWriter, r *http.Request) {
		from := any("sender@example.test")
		if r.URL.Path == "/api/v1/cli/message" {
			from = []any{map[string]any{"email": from}}
		}
		old := map[string]any{"message_id": 41, "kind": "account", "value": "001", "date": "2026-01-02T00:00:00Z"}
		change := map[string]any{"message_id": 42, "kind": "account", "value": "002", "date": "2026-01-03T00:00:00Z", "evidence": "opaque", "previous": []any{old}}
		writeJSONResponse(t, w, map[string]any{"id": 42, "sent_at": "2026-01-03T00:00:00Z", "from": from, "identifier_history_incomplete": true, "identifier_changes": []any{change}})
	})
	detail, err := NewEngineAdapter(c).GetMessage(t.Context(), 42)
	require.NoError(t, err)
	assert.True(t, detail.IdentifierHistoryIncomplete)
	require.Len(t, detail.IdentifierChanges, 1)
	change := detail.IdentifierChanges[0]
	require.Len(t, change.Previous, 1)
	assert.Equal(t, "001", change.Previous[0].Value)
	assert.Equal(t, "002", change.Value)
	cli, err := c.GetCLIMessage(t.Context(), "42")
	require.NoError(t, err)
	assert.True(t, cli.IdentifierHistoryIncomplete)
	assert.Equal(t, detail.IdentifierChanges, cli.IdentifierChanges)
}
