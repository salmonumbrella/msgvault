package cmd

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/cachebuild"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperArchive(t *testing.T) {
	for _, tc := range []struct {
		name                                                                                           string
		before, desired, dry, whole, restricted, wrongSource, wrongAccount, missingState, failReadback bool
		merged, mergedSource, syncActive, ignoreWrite, rejectWrite, failLocal                          bool
		busy, paused, historyOnly, excluded                                                            bool
		wantCode                                                                                       string
		writes                                                                                         int
	}{
		{name: "gate busy", writes: 1, desired: true, whole: true, busy: true},
		{name: "already archived with busy gate", before: true, desired: true, whole: true, busy: true},
		{name: "archive", desired: true, whole: true, writes: 1},
		{name: "local failure after verification", desired: true, whole: true, failLocal: true, writes: 1},
		{name: "paused account", desired: true, whole: true, paused: true, writes: 1},
		{name: "history only account", desired: true, whole: true, historyOnly: true, writes: 1},
		{name: "excluded account", desired: true, whole: true, excluded: true, writes: 1},
		{name: "already archived on excluded account", before: true, desired: true, whole: true, excluded: true},
		{name: "archive during sync", desired: true, whole: true, syncActive: true, writes: 1},
		{name: "unarchive", before: true, whole: true, writes: 1},
		{name: "already archived", before: true, desired: true, whole: true},
		{name: "already archived during sync", before: true, desired: true, whole: true, syncActive: true},
		{name: "already inbox", whole: true},
		{name: "preview", desired: true, dry: true, whole: true},
		{name: "explicit scope required", desired: true, wantCode: "invalid_request"},
		{name: "sender restricted", desired: true, whole: true, restricted: true, wantCode: "message_not_found"},
		{name: "wrong source", desired: true, whole: true, wrongSource: true, wantCode: "message_not_found"},
		{name: "account mismatch", desired: true, whole: true, wrongAccount: true, wantCode: "stale_identity"},
		{name: "merged chat", desired: true, whole: true, merged: true, wantCode: "stale_identity"},
		{name: "merged source", desired: true, whole: true, mergedSource: true, wantCode: "stale_identity"},
		{name: "readback mismatch", desired: true, whole: true, ignoreWrite: true, writes: 1, wantCode: "remote_unknown"},
		{name: "write rejected", desired: true, whole: true, rejectWrite: true, writes: 1, wantCode: "provider_write_failed"},
		{name: "unsupported state", desired: true, whole: true, missingState: true, wantCode: "archive_unsupported"},
		{name: "readback failure", desired: true, whole: true, failReadback: true, writes: 1, wantCode: "remote_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertions := assert.New(t)
			requirements := require.New(t)
			st := testutil.NewTestStore(t)
			source, err := st.GetOrCreateSource("beeper", "fixture-account")
			requirements.NoError(err)
			if tc.syncActive {
				execution, err := st.AcquireSyncExecutionContext(t.Context(), source.ID)
				requirements.NoError(err)
				t.Cleanup(func() { assert.NoError(t, execution.Release()) })
			}
			chatID := "!fixture:beeper.test"
			if tc.mergedSource {
				chatID = "msgvault-archive:42:conversation:7"
			}
			conv, err := st.EnsureConversation(t.Context(), source.ID, chatID, "Fixture")
			requirements.NoError(err)
			id, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "message", MessageType: "chat"})
			requirements.NoError(err)
			var mu sync.Mutex
			archived, writes, reads := tc.before, 0, 0
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				assertions.Equal("Bearer fixture", r.Header.Get("Authorization"))
				if r.Method == http.MethodPost {
					assertions.Equal("/v1/chats/"+chatID+"/archive", r.URL.Path)
					var payload map[string]bool
					if !assertions.NoError(json.NewDecoder(r.Body).Decode(&payload)) {
						http.Error(w, "invalid fixture request", http.StatusBadRequest)
						return
					}
					assertions.Equal(map[string]bool{"archived": tc.desired}, payload)
					if !tc.ignoreWrite {
						archived = payload["archived"]
					}
					writes++
					if tc.rejectWrite {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				reads++
				assertions.Equal(http.MethodGet, r.Method)
				assertions.Equal("/v1/chats/"+chatID, r.URL.Path)
				if writes > 0 && tc.failReadback {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				account := source.Identifier
				if tc.wrongAccount {
					account = "other"
				}
				state := map[string]any{"id": chatID, "accountID": account}
				if tc.merged {
					state["mergedIntoChatID"] = "!another:example.test"
				}
				if !tc.missingState {
					state["isArchived"] = archived
				}
				assertions.NoError(json.NewEncoder(w).Encode(state))
			}))
			t.Cleanup(provider.Close)
			cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
			cfg.Beeper.URL = provider.URL
			if tc.excluded {
				cfg.Beeper.ExcludeAccounts = []string{source.Identifier}
			}
			if tc.paused {
				requirements.NoError(st.SetArchiveMarker(t.Context(), store.BeeperReanchorMarkerKey(source.ID), "paused"))
			}
			if tc.historyOnly {
				_, err = st.UpdateSourceSettingsContext(t.Context(), source.ID, store.SourceSettingsUpdate{HistoryOnly: new(true)})
				requirements.NoError(err)
			}
			requirements.NoError(beeper.SaveToken(cfg.TokensDir(), "fixture"))
			adapter := &storeAPIAdapter{store: st, config: cfg}
			ref := agentgrant.SourceRef{Type: "beeper", Identifier: source.Identifier}
			if tc.restricted {
				ref.IncomingSenderKeys = []string{"codes@example.test"}
			}
			if tc.wrongSource {
				ref.Identifier = "other"
			}
			grant := &agentgrant.Grant{Permissions: []agentgrant.Permission{agentgrant.PermissionMessageArchive}, Sources: []agentgrant.SourceRef{ref}}
			if tc.failLocal {
				fail := `CREATE TRIGGER fail_observation BEFORE INSERT ON provider_conversation_observations BEGIN SELECT RAISE(ABORT,'fixture'); END`
				if st.IsPostgreSQL() {
					fail = "ALTER TABLE provider_conversation_observations ADD CONSTRAINT fixture_archive_failure CHECK (NOT is_archived)"
				}
				_, err = st.DB().ExecContext(t.Context(), fail)
				requirements.NoError(err)
			}
			gates, releases, refreshes := 0, 0, 0
			adapter.draftCacheRefresh = func(_ context.Context, account string) error {
				assertions.Equal(source.Identifier, account)
				refreshes++
				return nil
			}
			busy := errors.New("write gate is busy")
			result, err := adapter.ArchiveMessage(t.Context(), id, emailtags.ArchiveChange{Archived: &tc.desired, DryRun: tc.dry, WholeChat: tc.whole}, grant, func(context.Context) (func(), error) {
				mu.Lock()
				assertions.Equal(1, reads, "verify only after acquiring the gate")
				mu.Unlock()
				gates++
				if tc.busy {
					return nil, busy
				}
				return func() { releases++ }, nil
			})
			if tc.before == tc.desired || tc.dry || (tc.wantCode != "" && tc.wantCode != "remote_unknown") || tc.excluded || tc.historyOnly {
				assertions.Zero(gates)
			} else {
				assertions.Equal(1, gates)
			}
			if tc.busy {
				requirements.NoError(err)
				assertions.Zero(releases)
			} else {
				assertions.Equal(gates, releases)
			}
			var saved bool
			saveErr := st.DB().QueryRowContext(t.Context(), st.Rebind("SELECT is_archived FROM provider_conversation_observations WHERE conversation_id=?"), conv).Scan(&saved)
			if tc.before == tc.desired || tc.dry || tc.busy || tc.failLocal || tc.paused || tc.historyOnly || tc.excluded || tc.wantCode != "" {
				assertions.Zero(refreshes)
				requirements.ErrorIs(saveErr, sql.ErrNoRows)
			} else {
				assertions.Equal(1, refreshes)
				requirements.NoError(saveErr)
				assertions.Equal(tc.desired, saved)
			}
			if tc.wantCode != "" {
				var failure *emailtags.MessageTagError
				requirements.ErrorAs(err, &failure)
				assertions.Equal(tc.wantCode, failure.Code)
			} else {
				requirements.NoError(err)
				assertions.Equal(chatID, result.ChatID)
				assertions.Equal(tc.desired, result.Archived)
				assertions.Equal(tc.before != tc.desired, result.Changed)
				assertions.Equal(!tc.dry, result.Verified)
			}
			mu.Lock()
			defer mu.Unlock()
			assertions.Equal(tc.writes, writes)
			if tc.before == tc.desired {
				assertions.Equal(1, reads)
			} else if gates > 0 {
				assertions.Equal(2, reads)
			}
			if tc.restricted || tc.wrongSource || tc.mergedSource || !tc.whole {
				assertions.Zero(reads)
			}
			if tc.dry {
				assertions.Equal(tc.before, archived)
			}
		})
	}
}

func TestBeeperArchivePublishesVerifiedState(t *testing.T) {
	ctx := t.Context()
	cfg := lifecycleTestConfig(t.TempDir())
	path, analytics := cfg.DatabaseDSN(), cfg.AnalyticsDir()
	st := testutil.NewSQLiteTestStoreAt(t, path)
	source, err := st.GetOrCreateSource("beeper", "fixture")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(source.ID, "quiet", "direct_chat", "Quiet")
	require.NoError(t, err)
	at := time.Now().UTC().Add(-time.Hour)
	id, err := st.UpsertMessage(&store.Message{
		SourceID: source.ID, ConversationID: conv, SourceMessageID: "message",
		MessageType: "beeper", SentAt: sql.NullTime{Time: at, Valid: true},
	})
	require.NoError(t, err)
	err = st.ObserveProviderConversationsContext(ctx, source.ID, at,
		[]store.ProviderConversationObservation{{SourceConversationID: "quiet", IsArchived: new(false)}}, nil)
	require.NoError(t, err)
	_, err = cachebuild.Build(ctx, path, analytics, true)
	require.NoError(t, err)
	check := func(inbox string) {
		t.Helper()
		engine, err := query.NewDuckDBEngine(ctx, analytics, path, st.DB())
		require.NoError(t, err)
		defer func() { _ = engine.Close() }()
		rows, err := engine.ListConversations(ctx, query.TextFilter{InboxState: inbox})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, conv, rows[0].ConversationID)
	}
	check("inbox")

	var archived atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			assert.Equal(t, "/v1/chats/quiet/archive", r.URL.Path)
			archived.Store(true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/v1/chats/quiet", r.URL.Path)
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"id": "quiet", "accountID": "fixture", "isArchived": archived.Load(), "unreadCount": 0}))
	}))
	t.Cleanup(server.Close)
	cfg.Beeper.URL = server.URL
	require.NoError(t, beeper.SaveToken(cfg.TokensDir(), "fixture"))
	refreshes := 0
	adapter := &storeAPIAdapter{store: st, config: cfg, draftCacheRefresh: func(context.Context, string) error {
		refreshes++
		_, err := cachebuild.Build(ctx, path, analytics, false)
		require.NoError(t, err)
		return nil
	}}
	for n := range 2 {
		result, err := adapter.ArchiveMessage(ctx, id, emailtags.ArchiveChange{Archived: new(true), WholeChat: true}, nil, nil)
		require.NoError(t, err)
		assert.True(t, result.Verified)
		assert.Equal(t, n == 0, result.Changed)
		assert.Equal(t, 1, refreshes)
		check("outside")
	}
}
