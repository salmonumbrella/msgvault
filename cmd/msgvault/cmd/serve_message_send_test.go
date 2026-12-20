package cmd

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

const (
	messageSendTestAccount = "beeper-account"
	messageSendTestChat    = "!direct:beeper.local"
	messageSendTestReply   = "remote-original"
)

var messageSendTestSentAt = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// fakeBeeperSend records requests and answers like Beeper Desktop.
type fakeBeeperSend struct {
	replyID       string
	beforeReceipt func()
	draft         string
	afterUpload   func()
	wrongReceipt  bool
	mu            sync.Mutex
	requests      []string
	sent          map[string]any
	account       string
	merged        bool
	chatType      string // live chat type; empty means "single"
	sendStatus    int
	uploadStatus  int
	upload        string
}

func (f *fakeBeeperSend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+messageSendTestChat+"/messages/"+f.replyID:
		_, _ = fmt.Fprintf(w, `{"id":%q,"chatID":%q,"timestamp":%q}`, f.replyID, messageSendTestChat, messageSendTestSentAt.Format(time.RFC3339))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+messageSendTestChat:
		merge := "null"
		if f.merged {
			merge = "{}"
		}
		chatType := f.chatType
		if chatType == "" {
			chatType = "single"
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"accountID":%q,"type":%q,"merge":%s,"draft":%s}`, messageSendTestChat, f.account, chatType, merge, f.draft)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/assets/upload":
		file, _, err := r.FormFile("file")
		if err == nil {
			data, _ := io.ReadAll(file)
			f.upload = string(data)
			_ = file.Close()
		}
		if f.afterUpload != nil {
			f.afterUpload()
		}
		if f.uploadStatus != 0 {
			w.WriteHeader(f.uploadStatus)
			return
		}
		_, _ = io.WriteString(w, `{"uploadID":"upload-1"}`)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chats/"+messageSendTestChat+"/messages":
		_ = json.NewDecoder(r.Body).Decode(&f.sent)
		if f.sendStatus != 0 {
			w.WriteHeader(f.sendStatus)
			return
		}
		if f.beforeReceipt != nil {
			f.beforeReceipt()
		}
		if f.wrongReceipt {
			_, _ = io.WriteString(w, `{"chatID":"other","pendingMessageID":"pending-1"}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"chatID":%q,"pendingMessageID":"pending-1"}`, messageSendTestChat)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type messageSendFixture struct {
	store          *store.Store
	source         *store.Source
	person         *store.Person
	conversationID int64
	beeper         *fakeBeeperSend
	adapter        *storeAPIAdapter
}

// newMessageSendFixture archives a verified direct Beeper chat with one bound
// person whose person-wide delivery policy is send_allowed.
func newMessageSendFixture(t *testing.T, conversationType string) messageSendFixture {
	t.Helper()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("beeper", messageSendTestAccount)
	require.NoError(t, err)
	peer, err := st.EnsureParticipantByIdentifier("email", "peer@example.test", "Avery Example")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipant(peer)
	require.NoError(t, err)
	conversationID, err := st.EnsureConversationWithType(source.ID, messageSendTestChat, conversationType, "Avery Example")
	require.NoError(t, err)
	require.NoError(t, st.EnsureConversationParticipant(conversationID, peer, "member"))
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE sources SET last_sync_at=? WHERE id=?`), time.Now().UTC(), source.ID)
	require.NoError(t, err)
	require.NoError(t, st.SetConversationMessagingRouteEvidence(ctx, conversationID, store.MessagingRouteEvidence{
		ChatID: messageSendTestChat, AccountID: messageSendTestAccount, Network: "whatsapp", ProviderType: "single",
		ObservedAt: time.Now().UTC(), MembershipComplete: true, ParticipantIDs: []int64{peer},
	}))
	state, err := st.GetDeliveryPolicyContext(ctx, store.DeliveryPolicyQuery{PersonUID: person.VCardUID})
	require.NoError(t, err)
	_, err = st.SetDeliveryPolicyContext(ctx, store.DeliveryPolicyWrite{
		PersonUID: person.VCardUID, ExpectedRevision: state.Revision, Policy: store.DeliverySendAllowed,
		ScopeAcknowledgement: store.DeliveryPersonAllRoutes, Actor: "owner", Reason: "test",
	})
	require.NoError(t, err)
	fake := &fakeBeeperSend{replyID: messageSendTestReply, account: messageSendTestAccount, draft: "null"}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	cfg.Beeper.URL = server.URL
	require.NoError(t, beeper.SaveToken(cfg.TokensDir(), "test-token"))
	adapter := &storeAPIAdapter{
		store: st, config: cfg, logger: testLoggerValue(),
		beeperDraftPolicy: []config.GmailDraftSource{{SourceID: source.ID, Enabled: true}},
	}
	return messageSendFixture{store: st, source: source, person: person, conversationID: conversationID, beeper: fake, adapter: adapter}
}

func (f messageSendFixture) run(t *testing.T, req api.CLIRunRequest, flags ...string) (messageSendOutput, []api.CLIRunEvent, error) {
	t.Helper()
	req.Args = append([]string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--to", messageSendTestChat, "--json"}, flags...)
	// Model fresh owner CLI dispatch, which supplies a key even when omitted.
	if req.Grant == nil && !slices.Contains(flags, "--operation-id") {
		req.Args = append(req.Args, "--operation-id", rand.Text())
	}
	var events []api.CLIRunEvent
	err := f.adapter.runCLIMessageSend(t.Context(), req, func(event api.CLIRunEvent) error {
		events = append(events, event)
		return nil
	})
	var output messageSendOutput
	if len(events) > 0 {
		require.NoError(t, json.Unmarshal([]byte(events[len(events)-1].Data), &output))
	}
	return output, events, err
}

func TestMessageSendDeliversAdmittedText(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	f := newMessageSendFixture(t, "direct_chat")
	output, events, err := f.run(t, api.CLIRunRequest{}, "--body", "On my way", "--log-level=debug", "--verbose", "--log-sql", "--log-sql-slow-ms=5")
	require.NoError(err)
	require.Len(events, 1)
	assert.Equal(cliStreamStdout, events[0].Type)
	assert.Equal("accepted", output.Status)
	assert.Equal("pending-1", output.PendingMessageID)
	assert.Equal([]string{"GET /v1/chats/" + messageSendTestChat, "POST /v1/chats/" + messageSendTestChat + "/messages"}, f.beeper.requests)
	assert.Equal(map[string]any{"text": "On my way"}, f.beeper.sent)
}

func TestMessageSendUploadsOneFileAndReplies(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	f := newMessageSendFixture(t, "direct_chat")
	messageID, err := f.store.UpsertMessage(&store.Message{
		ConversationID: f.conversationID, SourceID: f.source.ID, SourceMessageID: messageSendTestReply,
		MessageType: "beeper", SentAt: sql.NullTime{Time: messageSendTestSentAt, Valid: true},
	})
	require.NoError(err)
	cwd := t.TempDir()
	require.NoError(os.WriteFile(filepath.Join(cwd, "photo.txt"), []byte("content"), 0o600))

	output, _, err := f.run(t, api.CLIRunRequest{Cwd: cwd}, "--file", "photo.txt", "--reply-to", strconv.FormatInt(messageID, 10))
	require.NoError(err)
	assert.Equal("accepted", output.Status)
	assert.Equal("photo.txt", output.FileName)
	assert.Equal(messageSendTestReply, output.ReplyToMessageID)
	assert.Equal("content", f.beeper.upload)
	assert.Equal(map[string]any{"replyToMessageID": messageSendTestReply, "attachment": map[string]any{"uploadID": "upload-1"}}, f.beeper.sent)
	assert.Equal([]string{
		"GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply,
		"GET /v1/chats/" + messageSendTestChat,
		"POST /v1/assets/upload",
		"GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply,
		"GET /v1/chats/" + messageSendTestChat,
		"POST /v1/chats/" + messageSendTestChat + "/messages",
	}, f.beeper.requests)
}

// Refusals before admission or by the delivery policy never contact Beeper.
func TestMessageSendRefusesWithoutContactingBeeper(t *testing.T) {
	for _, tc := range []struct {
		name, code, reason string
		conversationType   string
		setup              func(t *testing.T, f messageSendFixture) api.CLIRunRequest
		flags              []string
		// reply names an archived --reply-to target outside the sent chat.
		reply string
	}{
		{name: "person not approved", code: "draft_required", reason: "draft_required",
			setup: func(t *testing.T, f messageSendFixture) api.CLIRunRequest {
				t.Helper()
				state, err := f.store.GetDeliveryPolicyContext(t.Context(), store.DeliveryPolicyQuery{PersonUID: f.person.VCardUID})
				require.NoError(t, err)
				_, err = f.store.SetDeliveryPolicyContext(t.Context(), store.DeliveryPolicyWrite{
					PersonUID: f.person.VCardUID, ExpectedRevision: state.Revision, Policy: store.DeliveryDraftOnly, Actor: "owner", Reason: "test",
				})
				require.NoError(t, err)
				return api.CLIRunRequest{}
			}},
		{name: "group chat", code: "draft_required", reason: "chat_route_unverified", conversationType: "group_chat"},
		{name: "drafts grant disabled", code: "draft_disabled",
			setup: func(t *testing.T, f messageSendFixture) api.CLIRunRequest {
				t.Helper()
				f.adapter.beeperDraftPolicy = nil
				return api.CLIRunRequest{}
			}},
		{name: "draft lint error", code: "draft_lint_failed", flags: []string{"--body", "Hello [NAME]"}},
		{name: "source sync active", code: "sync_active",
			setup: func(t *testing.T, f messageSendFixture) api.CLIRunRequest {
				t.Helper()
				execution, err := f.store.AcquireSyncExecutionContext(t.Context(), f.source.ID)
				require.NoError(t, err)
				t.Cleanup(func() { _ = execution.Release() })
				return api.CLIRunRequest{}
			}},
		{name: "agent grant", code: "not_permitted",
			setup: func(t *testing.T, f messageSendFixture) api.CLIRunRequest {
				t.Helper()
				return api.CLIRunRequest{Grant: &agentgrant.Grant{Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate}}}
			}},
		{name: "relative file without working directory", code: "invalid_args", flags: []string{"--file", "photo.jpg"}},
		{name: "reply in another chat", code: "invalid_reply_target", reply: "other_chat"},
		{name: "reply from another source", code: "invalid_reply_target", reply: "other_source"},
		{name: "missing reply", code: "invalid_reply_target", reply: "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert, require := assert.New(t), require.New(t)
			conversationType := tc.conversationType
			if conversationType == "" {
				conversationType = "direct_chat"
			}
			f := newMessageSendFixture(t, conversationType)
			req := api.CLIRunRequest{}
			if tc.setup != nil {
				req = tc.setup(t, f)
			}
			flags := tc.flags
			if flags == nil {
				flags = []string{"--body", "On my way"}
			}
			if tc.reply != "" {
				flags = append(flags, "--reply-to", strconv.FormatInt(messageSendReplyOutsideChat(t, f, tc.reply), 10))
			}
			output, _, err := f.run(t, req, flags...)
			assertBeeperDraftCode(t, err, tc.code)
			if tc.reason != "" {
				assert.Equal(tc.code, output.Status)
				assert.Equal(tc.reason, output.Reason)
			}
			if tc.name == "person not approved" {
				assert.Equal(f.person.VCardUID, output.PersonUID)
			}
			require.Empty(f.beeper.requests)
		})
	}
}

// messageSendReplyOutsideChat returns the ID of an archived message that the
// sent chat cannot reply to: one in another chat of the same source, one in
// the same chat ID under another source, or an ID that was never archived.
func messageSendReplyOutsideChat(t *testing.T, f messageSendFixture, where string) int64 {
	t.Helper()
	sourceID, chat := f.source.ID, "!other:beeper.local"
	switch where {
	case "missing":
		return 999999
	case "other_source":
		other, err := f.store.GetOrCreateSource("beeper", "other-account")
		require.NoError(t, err)
		sourceID, chat = other.ID, messageSendTestChat
	}
	conversationID, err := f.store.EnsureConversationWithType(sourceID, chat, "direct_chat", "Other chat")
	require.NoError(t, err)
	id, err := f.store.UpsertMessage(&store.Message{
		ConversationID: conversationID, SourceID: sourceID, SourceMessageID: messageSendTestReply,
		MessageType: "beeper", SentAt: sql.NullTime{Time: messageSendTestSentAt, Valid: true},
	})
	require.NoError(t, err)
	return id
}

func TestMessageSendProviderOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		mutate     func(*fakeBeeperSend)
		file       bool
		requests   int
	}{
		{name: "unknown outcome", code: "remote_unknown", mutate: func(b *fakeBeeperSend) { b.sendStatus = 500 }, requests: 2},
		{name: "rejected", code: "provider_rejected", mutate: func(b *fakeBeeperSend) { b.sendStatus = 409 }, requests: 2},
		{name: "foreign account", code: "provider_identity_mismatch", mutate: func(b *fakeBeeperSend) { b.account = "other-account" }, requests: 1},
		{name: "merged chat", code: "not_supported", mutate: func(b *fakeBeeperSend) { b.merged = true }, requests: 1},
		{name: "upload rejected", code: "provider_rejected", mutate: func(b *fakeBeeperSend) { b.uploadStatus = 413 }, file: true, requests: 2},
		{name: "upload failed", code: "provider_unavailable", mutate: func(b *fakeBeeperSend) { b.uploadStatus = 500 }, file: true, requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			f := newMessageSendFixture(t, "direct_chat")
			tc.mutate(f.beeper)
			flags := []string{"--body", "On my way"}
			req := api.CLIRunRequest{}
			if tc.file {
				req.Cwd = t.TempDir()
				require.NoError(t, os.WriteFile(filepath.Join(req.Cwd, "photo.txt"), []byte("content"), 0o600))
				flags = append(flags, "--file", "photo.txt")
			}
			output, events, err := f.run(t, req, flags...)
			assertBeeperDraftCode(t, err, tc.code)
			assert.Equal(tc.code, output.Status)
			if assert.NotEmpty(events) {
				assert.Equal(cliStreamStderr, events[len(events)-1].Type)
			}
			assert.Len(f.beeper.requests, tc.requests)
		})
	}
}

// Archived route proof can lag the live chat. A chat Beeper now reports as
// anything but a direct chat gets no upload and no message.
func TestMessageSendRefusesChatThatIsNoLongerDirect(t *testing.T) {
	for _, chatType := range []string{"group", "channel"} {
		t.Run(chatType, func(t *testing.T) {
			assert, require := assert.New(t), require.New(t)
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.chatType = chatType
			req := api.CLIRunRequest{Cwd: t.TempDir()}
			require.NoError(os.WriteFile(filepath.Join(req.Cwd, "photo.txt"), []byte("content"), 0o600))
			output, events, err := f.run(t, req, "--body", "On my way", "--file", "photo.txt")
			assertBeeperDraftCode(t, err, "draft_required")
			assert.Equal("draft_required", output.Status)
			assert.Equal("chat_not_direct", output.Reason)
			if assert.NotEmpty(events) {
				assert.Equal(cliStreamStderr, events[len(events)-1].Type)
			}
			assert.Equal([]string{"GET /v1/chats/" + messageSendTestChat}, f.beeper.requests)
			assert.Empty(f.beeper.upload)
			assert.Nil(f.beeper.sent)
		})
	}
}

func TestParseMessageSendArgs(t *testing.T) {
	for _, args := range [][]string{
		{"--source-id=1", "--status-only"},
		{"--source-id=1", "--status-only=false", "--operation-id=id", "--to=chat", "--body=hello"},
		{"--source-id=1", "--reconcile=not-sent", "--operation-id=id", "--to=chat"},
		{"--source-id=1", "--reconcile=uncertain", "--operation-id=id"},
		{"--source-id=1", "--draft-id=d", "--revision=1"},
		{"--source-id=1", "--draft-id=d", "--revision=0", "--operation-id=id"},
		{"--source-id=1", "--draft-id=d", "--revision=1", "--operation-id=id", "--body="},
		{"--source-id=1", "--draft-id=d", "--revision=1", "--operation-id=id", "--to=chat"},
		{"--source-id=1", "--to=chat", "--body=hi", "--operation-id= "},
		{"--to", "chat", "--body", "hi"},
		{"--source-id", "1", "--account", "a", "--to", "chat", "--body", "hi"},
		{"--source-id", "1", "--body", "hi"},
		{"--source-id", "1", "--to", "chat"},
		{"--source-id", "1", "--to", "chat", "--body", "hi", "--body", "again"},
		{"--source-id", "1", "--to", "chat", "--body", "hi", "--cc", "x"},
		{"--source-id", "1", "--to", "chat", "--file", ""},
		{"--source-id", "1", "--to", "chat", "positional"},
	} {
		_, err := parseMessageSendArgs(append([]string{"message", "send"}, args...))
		assertBeeperDraftCode(t, err, "invalid_args")
	}
	intent, err := parseMessageSendArgs([]string{"message", "send", "--source-id=7", "--to= chat ", "--file=/tmp/x", "--json"})
	require.NoError(t, err)
	assert.Equal(t, messageSendIntent{SourceID: 7, SourceIDSet: true, To: "chat", File: "/tmp/x", JSON: true}, intent)
	// The client forwards root logging flags; boolean ones never take a value.
	for _, logging := range [][]string{
		{"--log-level", "debug"},
		{"--log-level=warn"},
		{"--verbose", "--log-sql"},
		{"--verbose=false"},
		{"--log-sql-slow-ms", "5"},
		{"--log-sql-slow-ms=250"},
	} {
		args := append([]string{"message", "send"}, logging...)
		intent, err := parseMessageSendArgs(append(args, "--source-id", "7", "--to", "chat", "--body", "hi"))
		require.NoError(t, err, "flags: %v", logging)
		assert.Equal(t, messageSendIntent{SourceID: 7, SourceIDSet: true, To: "chat", Body: "hi"}, intent)
	}
	_, err = parseMessageSendArgs([]string{"message", "send", "--source-id", "7", "--to", "chat", "--body", "hi", "--verbose=maybe"})
	assertBeeperDraftCode(t, err, "invalid_args")
}

func (f messageSendFixture) delegated() api.CLIRunRequest {
	return api.CLIRunRequest{Grant: &agentgrant.Grant{
		Permissions: []agentgrant.Permission{agentgrant.PermissionMessageSend},
		Sources:     []agentgrant.SourceRef{{ID: f.source.ID, Type: "beeper", Identifier: messageSendTestAccount, SenderKeys: []string{messageSendTestAccount}}},
	}}
}

func TestMessageSendScope(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	for _, tc := range []struct {
		name   string
		change func(*agentgrant.SourceRef)
	}{
		{"wrong source", func(r *agentgrant.SourceRef) { r.ID++ }},
		{"wrong type", func(r *agentgrant.SourceRef) { r.Type = "imap" }},
		{"wrong account", func(r *agentgrant.SourceRef) { r.Identifier = "other" }},
		{"wrong sender", func(r *agentgrant.SourceRef) { r.SenderKeys = []string{"other"} }},
		{"omitted sender", func(r *agentgrant.SourceRef) { r.SenderKeys = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := f.delegated()
			tc.change(&req.Grant.Sources[0])
			_, _, err := f.run(t, req, "--body", "hello", "--operation-id", "test")
			assertBeeperDraftCode(t, err, "not_permitted")
		})
	}
	_, _, err := f.run(t, f.delegated(), "--body", "hello")
	assertBeeperDraftCode(t, err, "invalid_args")
	_, _, err = f.run(t, f.delegated(), "--file=/no-such-fixture", "--operation-id", "test")
	assertBeeperDraftCode(t, err, "not_permitted")
	require.Empty(t, f.beeper.requests)
}

func TestMessageSendReplay(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	req := f.delegated()
	flags := []string{"--operation-id", "one", "--body", "hello"}
	lock, err := f.store.AcquireSyncExecutionContext(t.Context(), f.source.ID)
	require.NoError(t, err)
	_, _, err = f.run(t, req, flags...)
	require.NoError(t, lock.Release())
	assertBeeperDraftCode(t, err, "sync_active")
	out, _, err := f.run(t, req, flags...)
	require.NoError(t, err)
	assert.Equal(t, "accepted", out.Status)
	assert.Zero(t, out.ArchivedMessageID)
	for _, args := range [][]string{
		{"--body", "hello "}, {"--body", "hello", "--reply-to", "99"},
	} {
		_, _, err = f.run(t, req, append([]string{"--operation-id", "one"}, args...)...)
		assertBeeperDraftCode(t, err, "operation_conflict")
	}
	id, err := f.store.UpsertMessage(&store.Message{ConversationID: f.conversationID, SourceID: f.source.ID, SourceMessageID: "different-final-id", MessageType: "beeper"})
	require.NoError(t, err)
	set := func(fields string) {
		_, err := f.store.DB().ExecContext(t.Context(), f.store.Rebind("UPDATE messages SET "+fields+" WHERE id = ?"), id)
		require.NoError(t, err)
	}
	for _, fields := range []string{"source_is_from_me = TRUE", "source_message_id = 'pending-1', source_is_from_me = NULL, identity_is_from_me = TRUE, is_from_me = TRUE", "source_is_from_me = FALSE"} {
		set(fields)
		out, _, err = f.run(t, req, flags...)
		require.NoError(t, err)
		assert.Zero(t, out.ArchivedMessageID)
	}
	set("source_is_from_me = TRUE")
	out, _, err = f.run(t, req, flags...)
	require.NoError(t, err)
	assert.Equal(t, id, out.ArchivedMessageID)
	assert.Len(t, f.beeper.requests, 2)
}

func TestMessageSendDraft(t *testing.T) {
	for _, tc := range []struct {
		name, draft, code string
		status            int
	}{
		{"same", `{"text":"saved"}`, "", 0},
		{"edited", `{"text":"edited"}`, "composer_changed", 0},
		{"rich", `{"text":"saved","attachments":[]}`, "composer_changed", 0},
		{"empty", "null", "composer_changed", 0},
		{"unreadable", "42", "not_supported", 0},
		{"unknown", `{"text":"saved"}`, "remote_unknown", 500},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			ctx := t.Context()
			d, err := f.store.CreateBeeperDraftContext(ctx, f.source.ID, messageSendTestChat, "saved")
			require.NoError(t, err)
			send := func(id, revision string) error {
				req := f.delegated()
				req.Args = []string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--draft-id", d.DraftID, "--revision", revision, "--operation-id", id}
				return f.adapter.runCLIMessageSend(ctx, req, nil)
			}
			assertBeeperDraftCode(t, send("pending", "1"), "revision_mismatch")
			_, err = f.store.FinishBeeperDraftContext(ctx, d.DraftID, d.Revision, "saved")
			require.NoError(t, err)
			assertBeeperDraftCode(t, send("stale", "2"), "revision_mismatch")
			assertBeeperDraftCode(t, send("pending", "1"), "revision_mismatch")
			require.Empty(t, f.beeper.requests)
			f.beeper.draft = tc.draft
			f.beeper.sendStatus = tc.status
			for range 2 {
				err = send("draft", "1")
				if tc.code == "" {
					require.NoError(t, err)
				} else {
					assertBeeperDraftCode(t, err, tc.code)
				}
			}
			assertBeeperDraftCode(t, send("draft", "2"), "operation_conflict")
			current, err := f.store.GetBeeperDraftContext(ctx, d.DraftID)
			require.NoError(t, err)
			assert.Equal(t, tc.code == "", current.DiscardedAt != nil)
			switch tc.code {
			case "":
				assertBeeperDraftCode(t, send("again", "1"), "revision_mismatch")
				assert.Equal(t, map[string]any{"text": "saved"}, f.beeper.sent)
				assert.Len(t, f.beeper.requests, 2)
			case "remote_unknown":
				assertBeeperDraftCode(t, send("again", "1"), "operation_conflict")
				out, err := f.inspect(t, api.CLIRunRequest{}, f.source.ID, "draft", "--reconcile=sent")
				require.NoError(t, err)
				assert.Equal(t, "confirmed_sent", out.Status)
				current, err = f.store.GetBeeperDraftContext(ctx, d.DraftID)
				require.NoError(t, err)
				require.NotNil(t, current.DiscardedAt)
				require.NoError(t, send("draft", "1"))
				assertBeeperDraftCode(t, send("new", "1"), "revision_mismatch")
				assert.Len(t, f.beeper.requests, 3)
			default:
				assert.Nil(t, f.beeper.sent)
				assert.Len(t, f.beeper.requests, 1)
			}
		})
	}
}

func TestMessageSendUncertain(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	f.beeper.wrongReceipt = true
	for _, id := range []string{"one", "one", "two"} {
		_, _, err := f.run(t, f.delegated(), "--operation-id", id, "--body", "hello")
		if id == "one" {
			assertBeeperDraftCode(t, err, "remote_unknown")
		} else {
			assertBeeperDraftCode(t, err, "operation_conflict")
		}
	}
	assert.Len(t, f.beeper.requests, 2)
}

func TestMessageSendFileReplay(t *testing.T) {
	temp := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, temp)
	}
	f := newMessageSendFixture(t, "direct_chat")
	req := api.CLIRunRequest{Cwd: t.TempDir()}
	send := func(name, body string) error {
		require.NoError(t, os.WriteFile(filepath.Join(req.Cwd, name), []byte(body), 0600))
		_, _, err := f.run(t, req, "--operation-id", "one", "--file", name)
		return err
	}
	require.NoError(t, send("one.txt", "hello"))
	require.NoError(t, send("one.txt", "hello"))
	assertBeeperDraftCode(t, send("one.txt", "bye"), "operation_conflict")
	assertBeeperDraftCode(t, send("two.txt", "hello"), "operation_conflict")
	require.NoError(t, os.Remove(filepath.Join(req.Cwd, "one.txt")))
	out, err := f.inspect(t, req, f.source.ID, "one", "--status-only")
	require.NoError(t, err)
	assert.Equal(t, "pending-1", out.PendingMessageID)
	assert.Equal(t, "one.txt", out.FileName)
	assert.Len(t, f.beeper.requests, 4)
	snapshots, err := filepath.Glob(filepath.Join(temp, "msgvault-send-*"))
	require.NoError(t, err)
	assert.Empty(t, snapshots)
}

func TestMessageSendFinalChecks(t *testing.T) {
	for _, change := range []string{"policy", "chat", "composer"} {
		t.Run(change, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			req := api.CLIRunRequest{Cwd: t.TempDir()}
			require.NoError(t, os.WriteFile(filepath.Join(req.Cwd, "test.txt"), []byte("hello"), 0600))
			f.beeper.afterUpload = func() {
				switch change {
				case "chat":
					f.beeper.chatType = "group"
				case "composer":
					f.beeper.draft = `{"text":"new"}`
				case "policy":
					_, err := f.store.SetDeliveryPolicyContext(t.Context(), store.DeliveryPolicyWrite{
						PersonUID: f.person.VCardUID, ExpectedRevision: 1, Policy: store.DeliveryDraftOnly, Actor: "owner", Reason: "test"})
					assert.NoError(t, err)
				}
			}
			for range 2 {
				out, _, err := f.run(t, req, "--operation-id", "one", "--file", "test.txt")
				code := "draft_required"
				if change == "composer" {
					code = "composer_changed"
				}
				assertBeeperDraftCode(t, err, code)
				assert.Equal(t, code, out.Status)
			}
			assert.Nil(t, f.beeper.sent)
			assert.Len(t, f.beeper.requests, 3)
		})
	}
}

func TestMessageSendLostClientResponse(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	req := f.delegated()
	req.Args = []string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--to", messageSendTestChat, "--body", "hello", "--operation-id", "lost"}
	err := f.adapter.runCLIMessageSend(t.Context(), req, func(api.CLIRunEvent) error { return io.ErrClosedPipe })
	assertBeeperDraftCode(t, err, "output_failed")
	out, _, err := f.run(t, req, "--body", "hello", "--operation-id", "lost")
	require.NoError(t, err)
	assert.Equal(t, "pending-1", out.PendingMessageID)
	assert.Len(t, f.beeper.requests, 2)
}

func TestMessageSendConcurrentRetry(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	req := f.delegated()
	flags := []string{"--body", "hello", "--operation-id", "race"}
	ready, release := make(chan struct{}), make(chan struct{})
	f.beeper.beforeReceipt = func() { close(ready); <-release }
	done := make(chan error, 1)
	go func() {
		first := f.delegated()
		first.Args = append([]string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--to", messageSendTestChat}, flags...)
		done <- f.adapter.runCLIMessageSend(t.Context(), first, nil)
	}()
	select {
	case <-ready:
	case err := <-done:
		require.FailNow(t, "send stopped before POST", "%v", err)
	}
	_, _, err := f.run(t, req, flags...)
	close(release)
	require.NoError(t, <-done)
	assertBeeperDraftCode(t, err, "sync_active")
	_, _, err = f.run(t, req, flags...)
	require.NoError(t, err)
	assert.Len(t, f.beeper.requests, 2)
}

func (f messageSendFixture) inspect(t *testing.T, req api.CLIRunRequest, sourceID int64, id string, flags ...string) (messageSendOutput, error) {
	t.Helper()
	req.Args = append([]string{"message", "send", "--source-id", strconv.FormatInt(sourceID, 10), "--operation-id", id, "--json"}, flags...)
	var out messageSendOutput
	err := f.adapter.runCLIMessageSend(t.Context(), req, func(e api.CLIRunEvent) error { return json.Unmarshal([]byte(e.Data), &out) })
	return out, err
}

func TestMessageSendReconcileLostPost(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	f.beeper.beforeReceipt = func() { panic(http.ErrAbortHandler) }
	send := func(id string) error {
		_, _, err := f.run(t, f.delegated(), "--body", "hello", "--operation-id", id)
		return err
	}
	assertBeeperDraftCode(t, send("lost"), "remote_unknown")
	assertBeeperDraftCode(t, send("different"), "operation_conflict")
	other, err := f.store.GetOrCreateSource("beeper", "personal")
	require.NoError(t, err)
	for _, flag := range []string{"--status-only", "--reconcile=not-sent"} {
		_, err = f.inspect(t, f.delegated(), f.source.ID, "lost", flag)
		assertBeeperDraftCode(t, err, "not_permitted")
		_, err = f.inspect(t, api.CLIRunRequest{}, other.ID, "lost", flag)
		assertBeeperDraftCode(t, err, "operation_not_found")
	}
	for i, flag := range []string{"--status-only", "--reconcile=not-sent", "--reconcile=not-sent", "--status-only"} {
		out, err := f.inspect(t, api.CLIRunRequest{}, f.source.ID, "lost", flag)
		require.NoError(t, err)
		if i > 0 {
			assert.Equal(t, "owner_confirmed", out.Reason)
			assert.Equal(t, "confirmed_not_sent", out.Status)
		} else {
			assert.Equal(t, "remote_unknown", out.Status)
		}
	}
	_, err = f.inspect(t, api.CLIRunRequest{}, f.source.ID, "lost", "--reconcile=sent")
	assertBeeperDraftCode(t, err, "operation_conflict")
	assertBeeperDraftCode(t, send("lost"), "confirmed_not_sent")
	assert.Len(t, f.beeper.requests, 2)
	f.beeper.beforeReceipt = nil
	require.NoError(t, send("new"))
	assert.Len(t, f.beeper.requests, 4)
}

func TestMessageSendReplyRekey(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	messageID, err := f.store.UpsertMessage(&store.Message{ConversationID: f.conversationID, SourceID: f.source.ID, SourceMessageID: messageSendTestReply, MessageType: "beeper", SentAt: sql.NullTime{Time: messageSendTestSentAt, Valid: true}})
	require.NoError(t, err)
	send := func(id string) error {
		_, _, err := f.run(t, f.delegated(), "--operation-id", id, "--body", "hello", "--reply-to", strconv.FormatInt(messageID, 10))
		return err
	}
	f.beeper.sendStatus = 500
	assertBeeperDraftCode(t, send("first"), "remote_unknown")
	f.beeper.sendStatus = 0
	_, err = f.store.DB().ExecContext(t.Context(), f.store.Rebind("UPDATE messages SET source_message_id = ? WHERE id = ?"), "new-reply", messageID)
	require.NoError(t, err)
	f.beeper.replyID = "new-reply"
	assertBeeperDraftCode(t, send("first"), "remote_unknown")
	assertBeeperDraftCode(t, send("second"), "operation_conflict")
	assert.Equal(t, messageSendTestReply, f.beeper.sent["replyToMessageID"])
	assert.Len(t, f.beeper.requests, 3)
	out, err := f.inspect(t, api.CLIRunRequest{}, f.source.ID, "first", "--reconcile=not-sent")
	require.NoError(t, err)
	assert.Equal(t, messageSendTestReply, out.ReplyToMessageID)
	require.NoError(t, send("second"))
	assert.Equal(t, "new-reply", f.beeper.sent["replyToMessageID"])
}

func TestMessageSendMixedGrant(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	personal, err := f.store.GetOrCreateSource("beeper", "personal")
	require.NoError(t, err)
	f.adapter.beeperDraftPolicy = append(f.adapter.beeperDraftPolicy, config.GmailDraftSource{SourceID: personal.ID, Enabled: true})
	req := f.delegated()
	req.Grant.Permissions = append(req.Grant.Permissions, agentgrant.PermissionDraftCreate)
	req.Grant.Sources = append(req.Grant.Sources, agentgrant.SourceRef{ID: personal.ID, Type: "beeper", Identifier: personal.Identifier})
	flags := []string{"--body", "hello", "--operation-id", "work"}
	_, _, err = f.run(t, req, flags...)
	require.NoError(t, err)
	f.source = personal
	_, _, err = f.run(t, req, flags...)
	assertBeeperDraftCode(t, err, "not_permitted")
	assert.Len(t, f.beeper.requests, 2)
}

func TestMessageSendRejectsMalformedDraftIDBeforeClaim(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	ctx := t.Context()
	d, err := f.store.CreateBeeperDraftContext(ctx, f.source.ID, messageSendTestChat, "saved")
	require.NoError(t, err)
	_, err = f.store.FinishBeeperDraftContext(ctx, d.DraftID, d.Revision, "saved")
	require.NoError(t, err)
	f.beeper.draft = `{"text":"saved"}`
	send := func(id string) error {
		req := f.delegated()
		req.Args = []string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--operation-id", "retry", "--draft-id", id, "--revision", "01"}
		return f.adapter.runCLIMessageSend(ctx, req, nil)
	}
	for _, suffix := range []string{"\r", "\n", "\r\n", "\x00"} {
		assertBeeperDraftCode(t, send(d.DraftID+suffix), "invalid_args")
	}
	require.Empty(t, f.beeper.requests)
	require.NoError(t, send(d.DraftID))
	assert.Len(t, f.beeper.requests, 2)
}

func TestMessageSendRecoverGeneratedIDAfterLostResponses(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	f.beeper.beforeReceipt = func() { panic(http.ErrAbortHandler) }
	req := api.CLIRunRequest{Args: []string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--to", messageSendTestChat, "--body", "hello", "--operation-id", rand.Text()}}
	err := f.adapter.runCLIMessageSend(t.Context(), req, func(api.CLIRunEvent) error { return io.ErrClosedPipe })
	assertBeeperDraftCode(t, err, "remote_unknown")
	_, events, err := f.run(t, f.delegated(), "--body", "hello", "--operation-id", "agent")
	assertBeeperDraftCode(t, err, "operation_conflict")
	assert.Empty(t, events)
	out, events, err := f.run(t, api.CLIRunRequest{}, "--body", "hello")
	assertBeeperDraftCode(t, err, "operation_conflict")
	require.Len(t, events, 1)
	assert.Equal(t, cliStreamStderr, events[0].Type)
	require.NotEmpty(t, out.OperationID)
	assert.Equal(t, "unresolved_send", out.Reason)
	status, err := f.inspect(t, api.CLIRunRequest{}, f.source.ID, out.OperationID, "--status-only")
	require.NoError(t, err)
	assert.Equal(t, "remote_unknown", status.Status)
	_, err = f.inspect(t, api.CLIRunRequest{}, f.source.ID, out.OperationID, "--reconcile=not-sent")
	require.NoError(t, err)
	assert.Len(t, f.beeper.requests, 2)
	f.beeper.beforeReceipt = nil
	retry, _, err := f.run(t, api.CLIRunRequest{}, "--body", "hello", "--operation-id", "replacement")
	require.NoError(t, err)
	assert.Equal(t, "accepted", retry.Status)
	assert.Len(t, f.beeper.requests, 4)
}

func TestMessageSendOwnerRecoveryIDBeforeDispatch(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	cmd := newMessageSendCommand()
	cmd.SetContext(t.Context())
	var stderr strings.Builder
	cmd.SetErr(&stderr)
	require.NoError(t, cmd.ParseFlags([]string{"--source-id", strconv.FormatInt(f.source.ID, 10), "--to", messageSendTestChat, "--body", "hello"}))
	args, err := daemonCLIArgsFromCobra(cmd, nil)
	require.NoError(t, err)
	request := api.CLIRunRequest{Args: append([]string{"message"}, args...)}
	assertBeeperDraftCode(t, f.adapter.runCLIMessageSend(t.Context(), request, nil), "invalid_args")
	require.Empty(t, f.beeper.requests)
	require.NoError(t, prepareSendOperation(cmd))
	id, ok := strings.CutPrefix(strings.TrimSpace(stderr.String()), "Retry this send with --operation-id ")
	require.True(t, ok)
	require.NotEmpty(t, id)
	args, err = daemonCLIArgsFromCobra(cmd, nil)
	require.NoError(t, err)
	request.Args = append([]string{"message"}, args...)
	err = f.adapter.runCLIMessageSend(t.Context(), request, func(api.CLIRunEvent) error { return io.ErrClosedPipe })
	assertBeeperDraftCode(t, err, "output_failed")
	out, _, err := f.run(t, api.CLIRunRequest{}, "--operation-id", id, "--body", "hello")
	require.NoError(t, err)
	assert.Equal(t, "pending-1", out.PendingMessageID)
	assert.Len(t, f.beeper.requests, 2)
}
