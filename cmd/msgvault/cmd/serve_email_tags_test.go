package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	imapapi "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/gmail"
	imaplib "go.kenn.io/msgvault/internal/imap"
	"go.kenn.io/msgvault/internal/oauth"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"golang.org/x/oauth2"
)

// The capability fake isolates source ownership and guarded archive saves.
type daemonTagGmailClient struct {
	*gmail.MockAPI

	tags func(context.Context, string, *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error)
}

func (c *daemonTagGmailClient) MessageTags(ctx context.Context, id string, change *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
	return c.tags(ctx, id, change)
}

func TestDaemonMessageTagsGmailReconciles(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("gmail", "owner@example.test")
	require.NoError(err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "thread-1", "Tags")
	require.NoError(err)
	mid, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "gmail-1", MessageType: "email"})
	require.NoError(err)
	tags := []string{"INBOX", "UNREAD"}
	writes, refreshes := 0, 0
	var receivedChange *emailtags.MessageTagChange
	client := &daemonTagGmailClient{MockAPI: gmail.NewMockAPI()}
	client.tags = func(ctx context.Context, id string, change *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
		assert.Equal("gmail-1", id)
		receivedChange = change
		result := &emailtags.MessageTagResult{Provider: "gmail", Tags: append([]string{}, tags...), Before: append([]string{}, tags...), AvailableTags: []emailtags.MessageTag{{ID: "Label_next", Name: "Next"}}}
		if change != nil {
			result.DryRun = change.DryRun
			if change.DryRun {
				result.Tags = []string{"INBOX", "UNREAD"}
				return result, nil
			}
			writes++
			tags = append(tags, "Label_next")
			result.Tags = append([]string{}, tags...)
		}
		result.Verified = true
		return result, nil
	}
	ctx := t.Context()
	a := &storeAPIAdapter{store: st, config: &config.Config{OAuth: config.OAuthConfig{ServiceAccountKey: "synthetic-service-account"}}, logger: slog.New(slog.DiscardHandler), emailTagClientFactory: func(ctx context.Context, source *store.Source) (gmail.API, error) {
		return client, nil
	}, draftCacheRefresh: func(context.Context, string) error { refreshes++; return nil }}
	change := &emailtags.MessageTagChange{Add: []string{"Label_next"}}
	got, err := a.MessageTags(ctx, mid, change, "", nil)
	require.NoError(err)
	assert.True(got.Verified)
	assert.Equal(mid, got.MessageID)
	msg, err := st.GetMessage(mid)
	require.NoError(err)
	assert.ElementsMatch([]string{"INBOX", "UNREAD", "Next"}, msg.Labels)
	assert.Equal(1, writes)
	assert.Equal(1, refreshes)
	// Source execution ownership must reject provider writes during a sync.
	execution, err := st.AcquireSyncExecutionContext(ctx, source.ID)
	require.NoError(err)
	_, err = a.MessageTags(ctx, mid, change, "", nil)
	var active *emailtags.MessageTagError
	require.ErrorAs(err, &active)
	assert.Equal("sync_active", active.Code)
	assert.Equal(1, writes)
	// Reads and previews write nothing, so they work during a sync.
	read, err := a.MessageTags(ctx, mid, nil, "", nil)
	require.NoError(err)
	assert.True(read.Verified)
	_, err = a.MessageTags(ctx, mid, &emailtags.MessageTagChange{Remove: []string{"Label_next"}, DryRun: true}, "", nil)
	require.NoError(err)
	require.NotNil(receivedChange)
	assert.True(receivedChange.DryRun)
	assert.Empty(receivedChange.Add)
	assert.Equal([]string{"Label_next"}, receivedChange.Remove)
	assert.Equal(1, writes)
	require.NoError(execution.Release())
	client.tags = func(context.Context, string, *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
		result := &emailtags.MessageTagResult{Provider: "gmail", Tags: []string{"INBOX", "Label_other"}, Before: append([]string{}, tags...)}
		return result, emailtags.Failure("remote_unknown", "readback failed", result, nil)
	}
	uncertain, err := a.MessageTags(ctx, mid, change, "", nil)
	require.Error(err)
	require.NotNil(uncertain)
	assert.Equal([]string{"INBOX", "Label_other"}, uncertain.Tags)
	assert.False(uncertain.Verified)
	msg, err = st.GetMessage(mid)
	require.NoError(err)
	assert.ElementsMatch([]string{"INBOX", "UNREAD", "Next"}, msg.Labels)
	client.tags = func(context.Context, string, *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
		return &emailtags.MessageTagResult{Provider: "gmail", Tags: append([]string{}, tags...), AvailableTags: []emailtags.MessageTag{{ID: "Label_next", Name: "Next"}}, Verified: true}, nil
	}
	// A moved local identity must make persistence fail, retaining remote evidence.
	a.emailTagClientFactory = func(ctx context.Context, s *store.Source) (gmail.API, error) {
		_, err := st.DB().ExecContext(ctx, st.Rebind(`UPDATE messages SET source_message_id=? WHERE id=?`), "changed-identity", mid)
		require.NoError(err)
		return client, nil
	}
	failed, err := a.MessageTags(ctx, mid, change, "", nil)
	require.Error(err)
	require.NotNil(failed)
	assert.True(failed.Verified)
	var failure *emailtags.MessageTagError
	require.ErrorAs(err, &failure)
	assert.Equal("remote_accepted_local_failed", failure.Code)
}

func TestDaemonMessageTagsReleaseFailureKeepsSavedResult(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	if !st.IsPostgreSQL() {
		t.Skip("requires PostgreSQL to disconnect the source lock session")
	}
	source, err := st.GetOrCreateSource("gmail", "owner@example.test")
	require.NoError(err)
	conversationID, err := st.EnsureConversation(t.Context(), source.ID, "thread-1", "Tags")
	require.NoError(err)
	messageID, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conversationID, SourceMessageID: "gmail-1", MessageType: "email"})
	require.NoError(err)
	client := &daemonTagGmailClient{MockAPI: gmail.NewMockAPI()}
	client.tags = func(ctx context.Context, id string, change *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
		assert.Equal("gmail-1", id)
		require.NotNil(change)
		assert.Equal([]string{"Label_next"}, change.Add)
		// Disconnect only this fixture's advisory-lock session. The archive
		// save uses another connection and must retain its successful result.
		var lockPID int
		require.NoError(st.DB().QueryRowContext(ctx, st.Rebind(`
			SELECT pid FROM pg_locks
			WHERE locktype='advisory' AND granted AND objsubid=1
			AND database=(SELECT oid FROM pg_database WHERE datname=current_database())
			AND ((classid::bigint << 32) | objid::bigint)=hashtextextended(
				current_schema() || ':msgvault-sync:' || CAST(CAST(? AS BIGINT) AS TEXT), 0)
		`), source.ID).Scan(&lockPID))
		var terminated bool
		require.NoError(st.DB().QueryRowContext(ctx, st.Rebind(`SELECT pg_terminate_backend(?, 5000)`), lockPID).Scan(&terminated))
		require.True(terminated)
		return &emailtags.MessageTagResult{
			Provider: "gmail", Tags: []string{"Label_next"}, Verified: true,
			AvailableTags: []emailtags.MessageTag{{ID: "Label_next", Name: "Next"}},
		}, nil
	}
	var logs bytes.Buffer
	var cachedLabels []string
	a := &storeAPIAdapter{
		store: st, config: &config.Config{OAuth: config.OAuthConfig{ServiceAccountKey: "synthetic-service-account"}},
		logger:                slog.New(slog.NewTextHandler(&logs, nil)),
		emailTagClientFactory: func(context.Context, *store.Source) (gmail.API, error) { return client, nil },
		draftCacheRefresh: func(ctx context.Context, account string) error {
			require.NoError(ctx.Err())
			assert.Equal("owner@example.test", account)
			message, err := st.GetMessageContext(ctx, messageID)
			require.NoError(err)
			cachedLabels = message.Labels
			return nil
		},
	}
	srv := api.NewServerWithOptions(api.ServerOptions{Config: a.config, Store: a, Logger: a.logger})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("/api/v1/messages/%d/tags", messageID), strings.NewReader(`{"add":["Label_next"]}`))
	req.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	srv.Router().ServeHTTP(response, req)
	assert.Equal(http.StatusOK, response.Code, response.Body.String())
	var result emailtags.MessageTagResult
	require.NoError(json.Unmarshal(response.Body.Bytes(), &result))
	assert.True(result.Verified)
	assert.Equal([]string{"Label_next"}, result.Tags)
	assert.Equal([]string{"Next"}, cachedLabels)
	assert.Contains(logs.String(), "release source")
	execution, err := st.AcquireSyncExecutionContext(t.Context(), source.ID)
	require.NoError(err, "a disconnected lock session must not leave the source busy")
	require.NoError(execution.Release())
}

func TestDaemonMessageTagsRevokedGrantUsesDefaultFactory(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	tokenJSON := fmt.Sprintf(`{"access_token":"expired","refresh_token":"synthetic-refresh","expiry":"2000-01-01T00:00:00Z","scopes":[%q]}`, oauth.ScopeGmailModify)
	tokenPath, restore := seedTokenEnv(t, tokenJSON)
	defer restore()
	cfg := testConfigValue()
	cfg.OAuth.ClientSecrets = filepath.Join(filepath.Dir(filepath.Dir(tokenPath)), "client_secret.json")
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.WriteString(w, `{"error":"invalid_grant"}`)
	}))
	t.Cleanup(provider.Close)
	var secrets map[string]map[string]any
	require.NoError(json.Unmarshal([]byte(fakeClientSecrets), &secrets))
	secrets["installed"]["token_uri"] = provider.URL
	encoded, err := json.Marshal(secrets)
	require.NoError(err)
	require.NoError(os.WriteFile(cfg.OAuth.ClientSecrets, encoded, 0600))
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("gmail", scopeEscalationAccount)
	require.NoError(err)
	conversationID, err := st.EnsureConversation(t.Context(), source.ID, "thread-1", "Tags")
	require.NoError(err)
	messageID, err := st.UpsertMessage(&store.Message{
		SourceID: source.ID, ConversationID: conversationID, SourceMessageID: "gmail-revoked", MessageType: "email",
	})
	require.NoError(err)
	ctx := testInvocationContext(t.Context(), cfg, invocationOptions{})
	ctx = context.WithValue(ctx, oauth2.HTTPClient, provider.Client())
	a := &storeAPIAdapter{store: st, config: cfg, logger: slog.New(slog.DiscardHandler)}
	result, err := a.MessageTags(ctx, messageID, &emailtags.MessageTagChange{Add: []string{"Label_next"}}, "", nil)
	require.Error(err)
	assert.Nil(result)
	failure, ok := errors.AsType[*emailtags.MessageTagError](err)
	require.True(ok)
	assert.Equal("provider_unavailable", failure.Code)
	assert.Contains(failure.Message, "msgvault add-account")
}

func TestDaemonMessageTagsReadonlyGrantDoesNotWrite(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	tokenPath, restore := seedTokenEnv(t, gmailReadonlyTokenJSON)
	defer restore()
	home := filepath.Dir(filepath.Dir(tokenPath))
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = home
	cfg.Data.DataDir = home
	cfg.OAuth.ClientSecrets = filepath.Join(home, "client_secret.json")
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("gmail", scopeEscalationAccount)
	require.NoError(err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "thread-1", "Tags")
	require.NoError(err)
	mid, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "gmail-1", MessageType: "email"})
	require.NoError(err)
	connects, writes := 0, 0
	a := &storeAPIAdapter{store: st, config: cfg, logger: slog.New(slog.DiscardHandler), emailTagClientFactory: func(context.Context, *store.Source) (gmail.API, error) {
		connects++
		return &daemonTagGmailClient{MockAPI: gmail.NewMockAPI(), tags: func(_ context.Context, _ string, change *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
			require.NotNil(change)
			assert.True(change.DryRun)
			assert.Equal([]string{"Label_next"}, change.Add)
			assert.Empty(change.Remove)
			if !change.DryRun {
				writes++
			}
			return &emailtags.MessageTagResult{Provider: "gmail", Tags: []string{"Label_next"}, DryRun: change.DryRun}, nil
		}}, nil
	}}
	_, err = a.MessageTags(t.Context(), mid, &emailtags.MessageTagChange{Add: []string{"Label_next"}}, "", nil)
	require.Error(err)
	var failure *emailtags.MessageTagError
	require.ErrorAs(err, &failure)
	assert.Equal("insufficient_scope", failure.Code)
	assert.Zero(connects)
	_, err = a.MessageTags(t.Context(), mid, &emailtags.MessageTagChange{Add: []string{"Label_next"}, DryRun: true}, "", nil)
	require.NoError(err)
	assert.Equal(1, connects)
	assert.Zero(writes)
}

func TestDaemonMessageTagsValidationBeforeAcquisition(t *testing.T) {
	for _, tc := range []struct {
		name, provider string
		change         emailtags.MessageTagChange
	}{
		{"key space", "gmail", emailtags.MessageTagChange{ActionKey: "has space", Add: []string{"Next"}}},
		{"key length", "gmail", emailtags.MessageTagChange{ActionKey: strings.Repeat("a", 129), Add: []string{"Next"}}},
		{"empty", "gmail", emailtags.MessageTagChange{}},
		{"atom", "imap", emailtags.MessageTagChange{Add: []string{"two words"}}},
		{"comma", "msmail", emailtags.MessageTagChange{Add: []string{"Next,Later"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			st := testutil.NewTestStore(t)
			source, err := st.GetOrCreateSource(tc.provider, "owner@example.test")
			require.NoError(err)
			conv, err := st.EnsureConversation(t.Context(), source.ID, "thread", "Tags")
			require.NoError(err)
			id, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "INBOX|1", MessageType: "email"})
			require.NoError(err)
			if tc.provider == "imap" {
				_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO imap_folder_state(source_id,mailbox,uidvalidity,uidnext) VALUES(?,?,?,?)`), source.ID, "INBOX", 77, 2)
				require.NoError(err)
				_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO imap_message_memberships(source_id,mailbox,uidvalidity,uid,message_id,flags) VALUES(?,?,?,?,?,?)`), source.ID, "INBOX", 77, 1, id, `[]`)
				require.NoError(err)
			}
			execution, err := st.AcquireSyncExecutionContext(t.Context(), source.ID)
			require.NoError(err)
			defer func() { require.NoError(execution.Release()) }()
			gate := api.NewSerialOperationGate()
			release, ok := gate.BeginLabeledWorkContext(t.Context(), "sync")
			require.True(ok)
			defer release()
			connects := 0
			a := &storeAPIAdapter{store: st, config: &config.Config{}, logger: slog.New(slog.DiscardHandler), emailTagClientFactory: func(context.Context, *store.Source) (gmail.API, error) {
				connects++
				return nil, errors.New("unexpected credentials")
			}}
			srv := api.NewServerWithOptions(api.ServerOptions{Config: a.config, Store: a, Logger: a.logger, OperationGate: gate})
			body, err := json.Marshal(tc.change)
			require.NoError(err)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("/api/v1/messages/%d/tags", id), strings.NewReader(string(body))).WithContext(ctx)
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			srv.Router().ServeHTTP(response, req)
			assert.Equal(http.StatusBadRequest, response.Code, response.Body.String())
			code := "invalid_tag"
			if tc.change.ActionKey != "" {
				code = "invalid_request"
			}
			assert.Contains(response.Body.String(), fmt.Sprintf(`"error":"%s"`, code))
			assert.Zero(connects)
		})
	}
}

func TestDaemonMessageTagsIMAPNativeKeywords(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	addr, _ := testutil.StartIMAPMemServerForDrafts(t, testutil.IMAPDraftServerOptions{MessagesPerMailbox: map[string]int{"INBOX": 1}, Caps: imapapi.CapSet{imapapi.CapIMAP4rev1: {}, imapapi.CapUIDPlus: {}}})
	host, portText, err := net.SplitHostPort(addr)
	require.NoError(err)
	port, err := strconv.Atoi(portText)
	require.NoError(err)
	cfg := &imaplib.Config{Host: host, Port: port, Username: testutil.IMAPTestUsername}
	raw, err := imapclient.DialInsecure(addr, nil)
	require.NoError(err)
	t.Cleanup(func() { _ = raw.Close() })
	require.NoError(raw.Login(testutil.IMAPTestUsername, testutil.IMAPTestPassword).Wait())
	selected, err := raw.Select("INBOX", nil).Wait()
	require.NoError(err)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("imap", cfg.Identifier())
	require.NoError(err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "thread-1", "Tags")
	require.NoError(err)
	mid, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "INBOX|1", MessageType: "email"})
	require.NoError(err)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO imap_folder_state(source_id,mailbox,uidvalidity,uidnext) VALUES(?,?,?,?)`), source.ID, "INBOX", selected.UIDValidity, 2)
	require.NoError(err)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO imap_message_memberships(source_id,mailbox,uidvalidity,uid,message_id,flags) VALUES(?,?,?,?,?,?)`), source.ID, "INBOX", selected.UIDValidity, 1, mid, `[]`)
	require.NoError(err)
	a := &storeAPIAdapter{store: st, config: &config.Config{}, logger: slog.New(slog.DiscardHandler), emailTagClientFactory: func(context.Context, *store.Source) (gmail.API, error) {
		return imaplib.NewClient(cfg, testutil.IMAPTestPassword), nil
	}}
	result, err := a.MessageTags(t.Context(), mid, &emailtags.MessageTagChange{ActionKey: "imap-key", Add: []string{"Next"}, Remove: []string{"Old"}}, "", nil)
	require.NoError(err)
	assert.True(result.Verified)
	var encoded string
	require.NoError(st.DB().QueryRowContext(t.Context(), st.Rebind(`SELECT flags FROM imap_message_memberships WHERE message_id=?`), mid).Scan(&encoded))
	assert.NotEqual("[]", encoded)
	// Simulate a crash after an addition landed but before the removal landed.
	_, err = raw.Store(imapapi.UIDSetNum(1), &imapapi.StoreFlags{Op: imapapi.StoreFlagsAdd, Flags: []imapapi.Flag{"Old"}}, nil).Collect()
	require.NoError(err)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`UPDATE provider_actions SET status='unknown' WHERE source_id=? AND action_key='imap-key'`), source.ID)
	require.NoError(err)
	change := &emailtags.MessageTagChange{ActionKey: "imap-key", Add: []string{"next"}, Remove: []string{"old"}}
	observed, err := a.MessageTags(t.Context(), mid, change, "", nil)
	var failure *emailtags.MessageTagError
	require.ErrorAs(err, &failure)
	assert.Equal("failed", failure.Receipt.Status)
	assert.True(emailtags.Contains(observed.Tags, "Old", true))
	assert.True(emailtags.Contains(observed.Tags, "Next", true))
	assert.NotContains(failure.Message, "nothing applied")
	recovered, err := a.MessageTags(t.Context(), mid, change, "", nil)
	require.NoError(err)
	assert.Equal("applied", recovered.Receipt.Status)
	assert.False(emailtags.Contains(recovered.Tags, "Old", true))
	assert.True(emailtags.Contains(recovered.Tags, "Next", true))
}

func TestTagProviderActionReadOnlyRecovery(t *testing.T) {
	f := newProviderActionFixture(t)
	st, id, a := f.st, f.id, f.adapter
	calls, writes := 0, 0
	tags := []string{"Label_old"}
	client := &daemonTagGmailClient{MockAPI: gmail.NewMockAPI()}
	client.tags = func(_ context.Context, _ string, change *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
		calls++
		if change != nil {
			writes++
			tags = []string{"Label_next"}
			return nil, emailtags.Failure("remote_unknown", "synthetic lost response", nil, nil)
		}
		return &emailtags.MessageTagResult{
			Provider: "gmail", Tags: tags, Before: tags, Verified: true,
			AvailableTags: []emailtags.MessageTag{{ID: "Label_old", Name: "Old"}, {ID: "Label_next", Name: "Next"}},
		}, nil
	}
	a.emailTagClientFactory = func(context.Context, *store.Source) (gmail.API, error) { return client, nil }
	change := &emailtags.MessageTagChange{ActionKey: "tags-key", Add: []string{"Label_next"}, Remove: []string{"Label_old"}}
	_, err := a.MessageTags(t.Context(), id, change, "", nil)
	var failure *emailtags.MessageTagError
	require.ErrorAs(t, err, &failure)
	require.NotNil(t, failure.Receipt)
	assert.Equal(t, "unknown", failure.Receipt.Status)
	recovered, err := a.MessageTags(t.Context(), id, change, "", nil)
	require.NoError(t, err)
	assert.Equal(t, "applied", recovered.Receipt.Status)
	assert.Equal(t, 1, writes)
	msg, err := st.GetMessage(id)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Next"}, msg.Labels)
	tags = []string{"Label_old"}
	target, err := st.EmailTagTargetContext(t.Context(), id, "")
	require.NoError(t, err)
	require.NoError(t, st.SaveEmailTagsContext(t.Context(), target, &emailtags.MessageTagResult{Provider: "gmail", Tags: tags, Verified: true, AvailableTags: recovered.AvailableTags}))
	replay, err := a.MessageTags(t.Context(), id, change, "", nil)
	require.NoError(t, err)
	assert.Equal(t, 3, calls)
	assert.Equal(t, 1, writes)
	assert.Equal(t, recovered.Receipt, replay.Receipt)
	assert.Equal(t, tags, replay.Tags)
	msg, err = st.GetMessage(id)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Old"}, msg.Labels)
}

func TestProviderActionRequestBytes(t *testing.T) {
	target := store.EmailTagTarget{Provider: "msmail"}
	target.MessageIdentityGuard = store.MessageIdentityGuard{ID: 7, SourceID: 42, SourceMessageID: "immutable-1"}
	change := &emailtags.MessageTagChange{Add: []string{"ς", "next"}, Remove: []string{"old"}}
	got, err := providerActionRequest(emailtags.KindEmailTags, target, change, nil)
	require.NoError(t, err)
	assert.JSONEq(t, `{"Kind":"email_tags","Provider":"msmail","SourceMessageID":"immutable-1","Mailbox":"","UIDValidity":0,"UID":0,"Add":["NEXT","Σ"],"Remove":["OLD"],"Archived":null}`, string(got))
	change.Add = []string{"Next", "σ"}
	again, err := providerActionRequest(emailtags.KindEmailTags, target, change, nil)
	require.NoError(t, err)
	assert.Equal(t, got, again)
}

func TestTagProviderActionReplayAfterLocalFailureAndMerge(t *testing.T) {
	f := newProviderActionFixture(t)
	st, source, id, a := f.st, f.source, f.id, f.adapter
	ctx := t.Context()
	calls := 0
	client := &daemonTagGmailClient{MockAPI: gmail.NewMockAPI()}
	client.tags = func(_ context.Context, _ string, input *emailtags.MessageTagChange) (*emailtags.MessageTagResult, error) {
		if input != nil {
			calls++
		}
		return &emailtags.MessageTagResult{Provider: "gmail", Tags: []string{"Label_next"}, AvailableTags: []emailtags.MessageTag{{ID: "Label_next", Name: "Next"}}, Verified: true}, nil
	}
	a.emailTagClientFactory = func(context.Context, *store.Source) (gmail.API, error) { return client, nil }
	change := &emailtags.MessageTagChange{ActionKey: "retry-key", Add: []string{"Label_next"}}
	if !st.IsPostgreSQL() {
		_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER fail_label_save BEFORE INSERT ON labels BEGIN SELECT RAISE(ABORT,'synthetic save failure'); END`)
		require.NoError(t, err)
		_, err = a.MessageTags(ctx, id, change, "", nil)
		var failure *emailtags.MessageTagError
		require.ErrorAs(t, err, &failure)
		require.Equal(t, "remote_accepted_local_failed", failure.Code)
		require.NotNil(t, failure.Receipt)
		assert.Equal(t, emailtags.StatusApplied, failure.Receipt.Status)
		_, err = st.DB().ExecContext(ctx, `DROP TRIGGER fail_label_save`)
		require.NoError(t, err)
	}
	result, err := a.MessageTags(ctx, id, change, "", nil)
	require.NoError(t, err)
	require.NotNil(t, result.Receipt)
	msg, err := st.GetMessage(id)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Next"}, msg.Labels)
	assert.Equal(t, 1, calls)
	into, err := st.GetOrCreateSource("gmail", "live`example.test")
	require.NoError(t, err)
	_, err = st.MergeSourcesContext(ctx, store.MergeSourcesRequest{FromSourceID: source.ID, IntoSourceID: into.ID})
	require.NoError(t, err)
	for _, key := range []string{"retry-key", "fresh-key"} {
		change.ActionKey = key
		_, err = a.MessageTags(ctx, id, change, "", nil)
		var failure *emailtags.MessageTagError
		require.ErrorAs(t, err, &failure)
		assert.Equal(t, "stale_identity", failure.Code)
		assert.Nil(t, failure.Receipt)
	}
	assert.Equal(t, 1, calls)
}
