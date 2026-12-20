// Package visualtest supplies fixtures for the local visual embedding protocol.
package visualtest

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"go.kenn.io/msgvault/internal/vector"
)

// RespondBuiltinDiscovery handles the pinned model discovery request.
func RespondBuiltinDiscovery(t *testing.T, w http.ResponseWriter, r *http.Request) bool {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != "/v1/models/nomic-embed-multimodal-v1.5" {
		return false
	}
	assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"model": vector.BuiltinVisualModel}))
	return true
}
