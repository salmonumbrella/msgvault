package beeper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reserved characters in room IDs must never change which chat receives a write.
func TestArchiveChatPath(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		write            func(*Client) error
	}{
		{"archive", "/v1/chats/%21room:example.test/archive", `{"archived":true}`, func(c *Client) error {
			return c.ArchiveChat(t.Context(), "!room:example.test", true)
		}},
		{"unarchive", "/v1/chats/%21room%2Fwith%3Fquery%23fragment%25:example.test/archive", `{"archived":false}`, func(c *Client) error {
			return c.ArchiveChat(t.Context(), "!room/with?query#fragment%:example.test", false)
		}},
		{"read through message", "/v1/chats/a%2Fb/read", `{"messageID":"m"}`, func(c *Client) error {
			return c.MarkChatRead(t.Context(), "a/b", "m")
		}},
		{"read all", "/v1/chats/a%2Fb/read", "{}", func(c *Client) error {
			return c.MarkChatRead(t.Context(), "a/b", "")
		}},
		{"unread", "/v1/chats/a%2Fb/unread", "{}", func(c *Client) error {
			return c.MarkChatUnread(t.Context(), "a/b")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.path, r.URL.EscapedPath())
				assert.Empty(t, r.URL.RawQuery)
				var body json.RawMessage
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				assert.JSONEq(t, tc.body, string(body))
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			client := NewClient(server.URL, testToken, 1000)
			require.NoError(t, tc.write(client))
			assert.Equal(t, 1, calls)
		})
	}
}
