package msmail

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	msgmime "go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/msgraph"
)

func TestMSMailDraftFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		rejected bool
	}{
		{"invalid JSON", 201, "{", false},
		{"missing id", 201, `{"changeKey":"v1","isDraft":true}`, false},
		{"missing change key", 201, `{"id":"a","isDraft":true}`, false},
		{"not draft", 201, `{"id":"a","changeKey":"v1","isDraft":false}`, false},
		{"no confirmation", 201, `{"id":"a","changeKey":"v1"}`, false},
		{"rejected", 400, `{"error":{"code":"invalid"}}`, true},
		{"forbidden", 403, "", true},
		{"throttled", 429, "", true},
		{"timeout", 408, "", false},
		{"server failure", 503, "", false},
		{"temporary redirect", 307, "", false},
		{"permanent redirect", 308, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts, other atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/me/messages" || r.Method != http.MethodPost {
					other.Add(1)
					_, _ = w.Write([]byte(`{"id":"replayed","changeKey":"v1","isDraft":true}`))
					return
				}
				posts.Add(1)
				w.Header().Set("Location", "/redirect")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(srv.Close)
			c := NewClient(srv.URL, func(context.Context) (string, error) { return "synthetic", nil }, 1000)
			receipt, err := c.CreateDraft(t.Context(), &msgmime.Message{Subject: "test"})
			require.Error(t, err)
			assert.Empty(t, receipt)
			assert.Equal(t, tc.rejected, DraftRejected(err))
			assert.EqualValues(t, 1, posts.Load())
			assert.Zero(t, other.Load())
		})
	}
}

func TestMSMailDraftTokenFailure(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	t.Cleanup(srv.Close)
	cause := errors.New("synthetic token failure")
	c := NewClient(srv.URL, func(context.Context) (string, error) { return "", cause }, 1000)
	receipt, err := c.CreateDraft(t.Context(), &msgmime.Message{})
	require.ErrorIs(t, err, msgraph.ErrNotSent)
	assert.ErrorIs(t, err, cause)
	assert.True(t, DraftRejected(err))
	assert.Empty(t, receipt)
	assert.Zero(t, requests.Load())
}
