package cmd

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func newBeeperMessageFixture(t *testing.T, kind, account, chatID string, msg store.Message) (*storeAPIAdapter, *store.Source, int64) {
	t.Helper()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource(kind, account)
	require.NoError(t, err)
	msg.SourceID = source.ID
	msg.ConversationID, err = st.EnsureConversation(t.Context(), source.ID, chatID, "Fixture")
	require.NoError(t, err)
	id, err := st.UpsertMessage(&msg)
	require.NoError(t, err)
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	require.NoError(t, beeper.SaveToken(cfg.TokensDir(), "fixture"))
	return &storeAPIAdapter{store: st, config: cfg}, source, id
}

func TestBeeperMarkRead(t *testing.T) {
	for _, tc := range []struct {
		name, code                                                                                                                    string
		writes                                                                                                                        int32
		unread, all, dry, done, disabled, restricted, wrongSource, gmail, onlyRead, unknown, mismatch, ignore, noMarker, failReadback bool
		status                                                                                                                        int
		fields                                                                                                                        map[string]any
	}{
		{name: "through N", writes: 1},
		{name: "all", all: true, writes: 1},
		{name: "unread capability absent", unread: true, writes: 1},
		{name: "marked unread only", unread: true, fields: map[string]any{"isMarkedUnread": true}, done: true},
		{name: "already read through", fields: map[string]any{"lastReadMessageSortKey": "100000000000000000000"}, done: true},
		{name: "preview", dry: true},
		{name: "disabled preview", disabled: true, dry: true, code: "state_write_disabled"},
		{name: "direction disabled", onlyRead: true, unread: true, code: "state_write_disabled"},
		{name: "sender restricted", restricted: true, code: "message_not_found"},
		{name: "wrong source", wrongSource: true, code: "message_not_found"},
		{name: "gmail", gmail: true, code: "unsupported_provider"},
		{name: "container", fields: map[string]any{"merge": map[string]any{}}, code: "stale_identity"},
		{name: "member", fields: map[string]any{"mergedIntoChatID": "parent"}, code: "stale_identity"},
		{name: "no count", fields: map[string]any{"unreadCount": nil}, code: "state_unsupported"},
		{name: "unread unsupported", unread: true, fields: map[string]any{"capabilities": map[string]bool{"markAsUnread": false}}, code: "state_unsupported"},
		{name: "invalidated message", unknown: true, code: "invalid_request"},
		{name: "reused message", mismatch: true, code: "stale_identity"},
		{name: "rejected", status: 400, writes: 1, code: "provider_write_failed"},
		{name: "server error", status: 500, writes: 1, code: "remote_unknown"},
		{name: "ignored", ignore: true, writes: 1},
		{name: "no marker", noMarker: true, writes: 1},
		{name: "readback failed", failReadback: true, writes: 1, code: "remote_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kind := "beeper"
			if tc.gmail {
				kind = "gmail"
			}
			sent := time.Unix(1700000000, 0).UTC()
			messageID := "message"
			if tc.unknown {
				messageID = "msgvault-invalidated:1"
			}
			a, source, id := newBeeperMessageFixture(t, kind, "account", "chat", store.Message{
				SourceMessageID: messageID, MessageType: kind, SentAt: sql.NullTime{Time: sent, Valid: true},
			})
			var writes atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					writes.Add(1)
					var body map[string]string
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
					if tc.all || tc.unread {
						assert.Empty(t, body)
					} else {
						assert.Equal(t, messageID, body["messageID"])
					}
					if tc.unread {
						assert.Equal(t, "/v1/chats/chat/unread", r.URL.Path)
					} else {
						assert.Equal(t, "/v1/chats/chat/read", r.URL.Path)
					}
					if tc.status != 0 {
						w.WriteHeader(tc.status)
						return
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				state := map[string]any{"id": "chat", "accountID": "account", "unreadCount": 5, "lastReadMessageSortKey": "9"}
				if tc.unread {
					state["unreadCount"] = 0
				}
				maps.Copy(state, tc.fields)
				if writes.Load() > 0 && !tc.ignore {
					if tc.failReadback {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					state["unreadCount"] = 2
					state["lastReadMessageSortKey"] = "10"
					if tc.all || tc.unread {
						state["unreadCount"] = 0
						state["isMarkedUnread"] = tc.unread
					}
				}
				if tc.noMarker {
					delete(state, "lastReadMessageSortKey")
				}
				if r.URL.Path != "/v1/chats/chat" {
					assert.False(t, tc.all || tc.unread)
					assert.Equal(t, "/v1/chats/chat/messages/"+messageID, r.URL.Path)
					if tc.unknown {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					timestamp := sent
					if tc.mismatch {
						timestamp = sent.Add(time.Hour)
					}
					state = map[string]any{"id": "message", "chatID": "chat", "timestamp": timestamp, "sortKey": "10"}
				}
				assert.NoError(t, json.NewEncoder(w).Encode(state))
			}))
			t.Cleanup(provider.Close)
			cfg := a.config
			cfg.Beeper.URL = provider.URL
			cfg.Beeper.StateWrites = []config.BeeperStateWrite{{SourceID: source.ID, Enabled: true, Allow: []string{"read", "unread"}}}
			if tc.disabled {
				cfg.Beeper.StateWrites = nil
			}
			if tc.onlyRead {
				cfg.Beeper.StateWrites[0].Allow = []string{"read"}
			}
			a.beeperStateWrites = snapshotBeeperStateWrites(cfg)
			grant := &agentgrant.Grant{Sources: []agentgrant.SourceRef{{Type: kind, Identifier: "account"}}}
			if tc.wrongSource {
				grant.Sources[0].Identifier = "other"
			}
			if tc.restricted {
				grant.Sources[0].IncomingSenderKeys = []string{"sender@example.test"}
			}
			read := !tc.unread
			got, err := a.MarkMessageRead(t.Context(), id, emailtags.ReadChange{Read: &read, All: tc.all, DryRun: tc.dry}, grant)
			assert.Equal(t, tc.writes, writes.Load())
			if tc.code != "" {
				var failure *emailtags.MessageTagError
				require.ErrorAs(t, err, &failure)
				assert.Equal(t, tc.code, failure.Code)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, !tc.done, got.Changed)
			if tc.dry {
				assert.Nil(t, got.After)
				assert.False(t, got.Verified)
				return
			}
			require.NotNil(t, got.After)
			assert.Equal(t, !tc.ignore && !tc.noMarker, got.Verified)
			if tc.done || tc.ignore {
				assert.Equal(t, got.Before, *got.After)
				return
			}
			if tc.all || tc.unread {
				assert.Equal(t, tc.all, got.After.Read)
				return
			}
			assert.Equal(t, 5, got.Before.UnreadCount)
			assert.Equal(t, 2, got.After.UnreadCount)
			assert.False(t, got.After.Read)
		})
	}
}

func TestMarkMessageReadDaemonAgentCLI(t *testing.T) {
	st, _, _, adapter, serverURL, owner, _ := newArchiveDaemon(t) //nolint:dogsled // Reuse the daemon and its owner client.
	source, err := st.GetOrCreateSource("beeper", "account")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "chat", "Fixture")
	require.NoError(t, err)
	id, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "message", MessageType: "beeper", SentAt: sql.NullTime{Time: time.Unix(1700000000, 0).UTC(), Valid: true}})
	require.NoError(t, err)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		if r.URL.Path == "/v1/chats/chat/messages/message" {
			_, _ = w.Write([]byte(`{"id":"message","chatID":"chat","timestamp":"2023-11-14T22:13:20Z","sortKey":"10"}`))
			return
		}
		assert.Equal(t, "/v1/chats/chat", r.URL.Path)
		_, _ = w.Write([]byte(`{"id":"chat","accountID":"account","unreadCount":3,"lastReadMessageSortKey":"10"}`))
	}))
	t.Cleanup(provider.Close)
	adapter.config.Beeper.URL = provider.URL
	require.NoError(t, beeper.SaveToken(adapter.config.TokensDir(), "fixture"))
	adapter.beeperStateWrites = []config.BeeperStateWrite{{SourceID: source.ID, Enabled: true, Allow: []string{"read", "unread"}}}
	token, err := owner.IssueAgentToken(t.Context(), "reader", []string{"message.mark_read"}, []int64{source.ID}, nil, nil, time.Time{})
	require.NoError(t, err)
	file := filepath.Join(t.TempDir(), "agent.token")
	require.NoError(t, os.WriteFile(file, []byte(token.Secret), 0600))
	for _, tc := range []struct {
		name string
		all  bool
	}{
		{name: "mark-read"},
		{name: "mark-read", all: true},
		{name: "mark-unread"},
	} {
		root := newRootCommand()
		root.AddCommand(newMessageReadCommand(true), newMessageReadCommand(false))
		args := []string{"--agent-url", serverURL, "--agent-token-file", file, "--agent-allow-insecure", tc.name, "--message", strconv.FormatInt(id, 10), "--dry-run", "--json"}
		if tc.all {
			args = append(args, "--all")
		}
		root.SetArgs(args)
		var output bytes.Buffer
		root.SetOut(&output)
		root.SetErr(&bytes.Buffer{})
		require.NoError(t, executeRootContext(t.Context(), root))
		var result emailtags.ReadResult
		require.NoError(t, json.Unmarshal(output.Bytes(), &result))
		assert.True(t, result.DryRun)
		assert.Equal(t, tc.all, result.Changed)
		assert.Equal(t, 3, result.Before.UnreadCount)
	}
	assert.Nil(t, newMessageReadCommand(false).Flags().Lookup("all"))
}

func TestMessageReadDecimalID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/session" {
			_, _ = w.Write([]byte(`{"authenticated":true,"auth_mode":"delegated"}`))
			return
		}
		assert.Equal(t, "/api/v1/messages/10/read", r.URL.Path)
		_, _ = w.Write([]byte(`{"message_id":10,"dry_run":true}`))
	}))
	t.Cleanup(server.Close)
	file := filepath.Join(t.TempDir(), "agent.token")
	require.NoError(t, os.WriteFile(file, []byte("fixture"), 0600))
	for _, name := range []string{"mark-read", "mark-unread"} {
		for _, id := range []string{"010", "0x10"} {
			root := newRootCommand()
			root.AddCommand(newMessageReadCommand(true), newMessageReadCommand(false))
			root.SetArgs([]string{"--agent-url", server.URL, "--agent-token-file", file, "--agent-allow-insecure", name, "--message", id, "--dry-run", "--json"})
			var output bytes.Buffer
			root.SetOut(&output)
			root.SetErr(&bytes.Buffer{})
			err := executeRootContext(t.Context(), root)
			if id == "0x10" {
				assert.ErrorContains(t, err, "--message must be a positive archived message ID")
				continue
			}
			require.NoError(t, err)
			assert.Contains(t, output.String(), `"message_id":10`)
		}
	}
}
