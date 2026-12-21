package cmd

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
	replacementChat        = "!replacement:beeper.local"
	replacementParent      = "remote-new"
)

var messageSendTestSentAt = time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)

// fakeBeeperSend records requests and answers like Beeper Desktop.
type fakeBeeperSend struct {
	mu           sync.Mutex
	requests     []string
	sent         map[string]any
	account      string
	capabilities string
	readback     string
	parentState  string
	replacement  string
	receiptChat  string
	merged       bool
	chatType     string // live chat type; empty means "single"
	chatStatus   int
	sendStatus   int
	uploadStatus int
	upload       string
}

func (f *fakeBeeperSend) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+replacementChat:
		_, _ = fmt.Fprintf(w, `{"id":%q,"accountID":%q,"type":"single","capabilities":{"reply":0,"thread":2}}`, replacementChat, f.account)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+replacementChat+"/messages/"+replacementParent:
		_, _ = fmt.Fprintf(w, `{"id":%q,"chatID":%q,"timestamp":%q}`, replacementParent, replacementChat, messageSendTestSentAt.Format(time.RFC3339))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+messageSendTestChat+"/messages/"+messageSendTestReply:
		switch f.parentState {
		case "timeout":
			w.WriteHeader(http.StatusRequestTimeout)
			return
		case "missing":
			w.WriteHeader(http.StatusNotFound)
			return
		case "foreign account":
			_, _ = fmt.Fprintf(w, `{"id":%q,"chatID":%q,"timestamp":%q,"accountID":"other-account"}`, messageSendTestReply, messageSendTestChat, messageSendTestSentAt.Format(time.RFC3339))
			return
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"chatID":%q,"timestamp":%q,"isDeleted":%t,"isHidden":%t}`, messageSendTestReply, messageSendTestChat, messageSendTestSentAt.Format(time.RFC3339), f.parentState == "deleted", f.parentState == "hidden")
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+messageSendTestChat:
		if f.chatStatus != 0 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(f.chatStatus)
			return
		}
		merge := "null"
		if f.merged {
			merge = "{}"
		}
		chatType := f.chatType
		if chatType == "" {
			chatType = "single"
		}
		chat := messageSendTestChat
		if f.replacement != "" {
			chat = f.replacement
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"accountID":%q,"type":%q,"merge":%s,"capabilities":%s}`, chat, f.account, chatType, merge, f.capabilities)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/chats/"+messageSendTestChat+"/messages/pending-1":
		switch f.readback {
		case "":
			w.WriteHeader(http.StatusNotFound)
		case "timeout":
			<-r.Context().Done()
		default:
			_, _ = io.WriteString(w, f.readback)
		}
	case r.Method == http.MethodPost && r.URL.Path == "/v1/assets/upload":
		file, _, err := r.FormFile("file")
		if err == nil {
			data, _ := io.ReadAll(file)
			f.upload = string(data)
			_ = file.Close()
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
		_, _ = fmt.Fprintf(w, `{"chatID":%q,"pendingMessageID":"pending-1"}`, f.receiptChat)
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

func messageSendAttachment(t *testing.T) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "photo.txt")
	writeFile(t, file, "content")
	return file
}

func messageSendRoute(t *testing.T, st *store.Store, sourceID int64, chat, conversationType string) (conversationID, peer int64) {
	t.Helper()
	var err error
	peer, err = st.EnsureParticipantByIdentifier("email", "peer@example.test", "Avery Example")
	require.NoError(t, err)
	conversationID, err = st.EnsureConversationWithType(sourceID, chat, conversationType, "Avery Example")
	require.NoError(t, err)
	require.NoError(t, st.EnsureConversationParticipant(conversationID, peer, "member"))
	require.NoError(t, st.SetConversationMessagingRouteEvidence(t.Context(), conversationID, store.MessagingRouteEvidence{
		ChatID: chat, AccountID: messageSendTestAccount, Network: "whatsapp", ProviderType: "single",
		ObservedAt: time.Now().UTC(), MembershipComplete: true, ParticipantIDs: []int64{peer},
	}))
	return conversationID, peer
}

// newMessageSendFixture archives a verified direct Beeper chat with one bound
// person whose person-wide delivery policy is send_allowed.
func newMessageSendFixture(t *testing.T, conversationType string) messageSendFixture {
	t.Helper()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("beeper", messageSendTestAccount)
	require.NoError(t, err)
	conversationID, peer := messageSendRoute(t, st, source.ID, messageSendTestChat, conversationType)
	person, _, err := st.CreatePersonFromParticipant(peer)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE sources SET last_sync_at=? WHERE id=?`), time.Now().UTC(), source.ID)
	require.NoError(t, err)
	state, err := st.GetDeliveryPolicyContext(ctx, store.DeliveryPolicyQuery{PersonUID: person.VCardUID})
	require.NoError(t, err)
	_, err = st.SetDeliveryPolicyContext(ctx, store.DeliveryPolicyWrite{
		PersonUID: person.VCardUID, ExpectedRevision: state.Revision, Policy: store.DeliverySendAllowed,
		ScopeAcknowledgement: store.DeliveryPersonAllRoutes, Actor: "owner", Reason: "test",
	})
	require.NoError(t, err)
	fake := &fakeBeeperSend{account: messageSendTestAccount, receiptChat: messageSendTestChat, capabilities: `{"reply":2,"thread":1}`}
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
	return f.runTo(t, req, messageSendTestChat, flags...)
}

func (f messageSendFixture) runTo(t *testing.T, req api.CLIRunRequest, chat string, flags ...string) (messageSendOutput, []api.CLIRunEvent, error) {
	t.Helper()
	req.Args = append([]string{"message", "send", "--source-id", strconv.FormatInt(f.source.ID, 10), "--to", chat, "--json"}, flags...)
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
	messageID := f.archiveReplyMessage(t, messageSendTestReply)
	cwd := filepath.Dir(messageSendAttachment(t))

	output, _, err := f.run(t, api.CLIRunRequest{Cwd: cwd}, "--file", "photo.txt", "--reply-to", strconv.FormatInt(messageID, 10))
	require.NoError(err)
	assert.Equal("accepted", output.Status)
	assert.Equal("photo.txt", output.FileName)
	assert.Equal(messageSendTestReply, output.ReplyToMessageID)
	assert.Equal("content", f.beeper.upload)
	assert.Equal(map[string]any{"replyToMessageID": messageSendTestReply, "attachment": map[string]any{"uploadID": "upload-1"}}, f.beeper.sent)
	assert.Equal([]string{
		"GET /v1/chats/" + messageSendTestChat,
		"GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply,
		"POST /v1/assets/upload",
		"POST /v1/chats/" + messageSendTestChat + "/messages",
		"GET /v1/chats/" + messageSendTestChat + "/messages/pending-1",
	}, f.beeper.requests)
	assert.Equal("unavailable", output.Placement.Link)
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
				req.Cwd = filepath.Dir(messageSendAttachment(t))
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
			assert := assert.New(t)
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.chatType = chatType
			req := api.CLIRunRequest{Cwd: filepath.Dir(messageSendAttachment(t))}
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

func (f messageSendFixture) archiveReplyMessage(t *testing.T, native string) int64 {
	t.Helper()
	id, err := f.store.UpsertMessage(&store.Message{
		ConversationID: f.conversationID, SourceID: f.source.ID, SourceMessageID: native, MessageType: "beeper", SentAt: sql.NullTime{Time: messageSendTestSentAt, Valid: true},
	})
	require.NoError(t, err)
	return id
}

func TestMessageSendPlacementBeforeUpload(t *testing.T) {
	for _, tc := range []struct {
		name, caps, reason string
		thread             bool
	}{
		{"partial", `{"reply":2,"thread":1}`, "thread_not_fully_supported", true},
		{"no selector", `{"reply":2,"thread":2}`, "thread_selector_unavailable", true},
		{"missing", `{}`, "reply_not_fully_supported", false},
		{"malformed", `{"reply":"2","thread":2}`, "reply_not_fully_supported", false},
		{"future", `{"reply":3}`, "reply_not_fully_supported", false},
		{"limited", `{"reply":1}`, "reply_not_fully_supported", false},
		{"unknown thread", `{"reply":2,"thread":false}`, "thread_not_fully_supported", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.capabilities = tc.caps
			id := f.archiveReplyMessage(t, messageSendTestReply)
			file := messageSendAttachment(t)
			const body = " Yes\n  tomorrow\n"
			output, events, err := f.run(t, api.CLIRunRequest{}, "--body", body, "--file", file, "--reply-to", strconv.FormatInt(id, 10), "--require-thread="+strconv.FormatBool(tc.thread))
			assertBeeperDraftCode(t, err, "draft_required")
			require.Len(t, events, 1)
			assert.Equal(t, cliStreamStderr, events[0].Type)
			assert.Equal(t, tc.reason, output.Reason)
			require.NotNil(t, output.Body)
			assert.Equal(t, body, *output.Body)
			assert.Equal(t, file, output.File)
			require.NotNil(t, output.Placement)
			assert.Equal(t, id, output.Placement.ParentID)
			assert.Equal(t, messageSendTestReply, output.ReplyToMessageID)
			assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat, "GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply}, f.beeper.requests)
		})
	}
}

func TestMessageSendReplyReadback(t *testing.T) {
	const confirmed = `{"id":"pending-1","accountID":"beeper-account","chatID":"!direct:beeper.local","isSender":true,"linkedMessageID":"remote-original"}`
	for _, tc := range []struct{ name, response, want string }{
		{"linked", confirmed, "confirmed"},
		{"wrong parent", strings.Replace(confirmed, "remote-original", "other", 1), "mismatched"},
		{"wrong sender", strings.Replace(confirmed, `"isSender":true`, `"isSender":false`, 1), "unavailable"},
		{"wrong account", strings.Replace(confirmed, "beeper-account", "other", 1), "unavailable"},
		{"final ID", strings.Replace(confirmed, "pending-1", "final-1", 1), "confirmed"},
		{"missing ID", strings.Replace(confirmed, "pending-1", "", 1), "unavailable"},
		{"wrong chat", strings.Replace(confirmed, "direct", "other", 1), "unavailable"},
		{"hidden", strings.Replace(confirmed, "{", `{"isHidden":true,`, 1), "unavailable"},
		{"deleted", strings.Replace(confirmed, "{", `{"isDeleted":true,`, 1), "unavailable"},
		{"reaction", strings.Replace(confirmed, "{", `{"type":"REACTION",`, 1), "unavailable"},
		{"missing link", strings.Replace(confirmed, "remote-original", "", 1), "unavailable"},
		{"timeout", "timeout", "unavailable"},
		{"wrong receipt", confirmed, "mismatched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			id := f.archiveReplyMessage(t, messageSendTestReply)
			f.beeper.readback = tc.response
			if tc.name == "wrong receipt" {
				f.beeper.receiptChat = "other"
			}
			output, _, err := f.run(t, api.CLIRunRequest{}, "--body", "Yes", "--reply-to", strconv.FormatInt(id, 10))
			require.NoError(t, err)
			assert.Equal(t, "accepted", output.Status)
			assert.Equal(t, "pending-1", output.PendingMessageID)
			require.NotNil(t, output.Placement)
			assert.Equal(t, tc.want, output.Placement.Link)
			assert.Equal(t, map[string]any{"text": "Yes", "replyToMessageID": messageSendTestReply}, f.beeper.sent)
			f.beeper.mu.Lock()
			defer f.beeper.mu.Unlock()
			assert.Equal(t, 1, strings.Count(strings.Join(f.beeper.requests, "\n"), "POST "))
			if tc.name == "wrong receipt" {
				assert.Len(t, f.beeper.requests, 3)
			}
		})
	}
}

func TestMessageSendReplacementNeedsFreshCheck(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	id := f.archiveReplyMessage(t, messageSendTestReply)
	f.beeper.replacement = replacementChat
	flags := []string{"--body", "Yes", "--reply-to", strconv.FormatInt(id, 10)}
	_, _, err := f.run(t, api.CLIRunRequest{}, flags...)
	assertBeeperDraftCode(t, err, "provider_identity_mismatch")
	assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat}, f.beeper.requests)
	// Explicitly select a different admitted chat with its own archived parent.
	f.conversationID, _ = messageSendRoute(t, f.store, f.source.ID, replacementChat, "direct_chat")
	newID := f.archiveReplyMessage(t, replacementParent)
	file := messageSendAttachment(t)
	output, _, err := f.runTo(t, api.CLIRunRequest{}, replacementChat, "--body", "Yes", "--file", file, "--reply-to", strconv.FormatInt(newID, 10))
	assertBeeperDraftCode(t, err, "draft_required")
	assert.Equal(t, "reply_not_fully_supported", output.Reason)
	assert.Equal(t, replacementParent, output.ReplyToMessageID)
	assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat, "GET /v1/chats/" + replacementChat, "GET /v1/chats/" + replacementChat + "/messages/" + replacementParent}, f.beeper.requests)
}

func TestMessageSendRefusesUnavailableParent(t *testing.T) {
	for _, state := range []string{"deleted", "hidden", "missing"} {
		t.Run(state, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.parentState = state
			f.beeper.capabilities = `{}`
			id := f.archiveReplyMessage(t, messageSendTestReply)
			file := messageSendAttachment(t)
			_, _, err := f.run(t, api.CLIRunRequest{}, "--file", file, "--reply-to", strconv.FormatInt(id, 10))
			assertBeeperDraftCode(t, err, "invalid_reply_target")
			assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat, "GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply}, f.beeper.requests)
		})
	}
}

func TestBeeperReplyRefusesForeignParentAccount(t *testing.T) {
	for _, action := range []string{"preview", "send"} {
		t.Run(action, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.parentState = "foreign account"
			f.beeper.capabilities = `{}`
			id := f.archiveReplyMessage(t, messageSendTestReply)
			var err error
			if action == "preview" {
				_, err = f.preview(t, nil, id, "--json")
			} else {
				file := messageSendAttachment(t)
				_, _, err = f.run(t, api.CLIRunRequest{}, "--body", "Yes", "--file", file, "--reply-to", strconv.FormatInt(id, 10))
			}
			assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat, "GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply}, f.beeper.requests)
			assertBeeperDraftCode(t, err, "invalid_reply_target")
		})
	}
}

func TestBeeperReplyRequiresVerifiedParent(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	f.beeper.parentState = "timeout"
	id := f.archiveReplyMessage(t, messageSendTestReply)
	data, err := f.preview(t, nil, id, "--json")
	assertBeeperDraftCode(t, err, "provider_unavailable")
	assert.Empty(t, data)
	_, _, err = f.run(t, api.CLIRunRequest{}, "--body", "Yes", "--reply-to", strconv.FormatInt(id, 10))
	assertBeeperDraftCode(t, err, "provider_unavailable")
	assert.NotContains(t, strings.Join(f.beeper.requests, "\n"), "POST ")
}

func TestBeeperReplyParentTimeout(t *testing.T) {
	for _, tc := range []struct{ name, caps, reason string }{
		{"missing capabilities", `{}`, "reply_not_fully_supported"},
		{"partial thread", `{"reply":2,"thread":1}`, "thread_not_fully_supported"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.capabilities = tc.caps
			f.beeper.parentState = "timeout"
			id := f.archiveReplyMessage(t, messageSendTestReply)
			const body = "First\nSecond\n"
			data, err := f.preview(t, nil, id, "--require-thread", "--json")
			require.NoError(t, err)
			var preview messageSendOutput
			require.NoError(t, json.Unmarshal([]byte(data), &preview))
			file := messageSendAttachment(t)
			send, _, err := f.run(t, api.CLIRunRequest{}, "--body", body, "--file", file, "--reply-to", strconv.FormatInt(id, 10), "--require-thread")
			assertBeeperDraftCode(t, err, "draft_required")
			assert.Equal(t, file, send.File)
			for _, output := range []messageSendOutput{preview, send} {
				assert.Equal(t, "draft_required", output.Status)
				assert.Equal(t, tc.reason, output.Reason)
				require.NotNil(t, output.Body)
				assert.Equal(t, body, *output.Body)
			}
			chat := "GET /v1/chats/" + messageSendTestChat
			parent := chat + "/messages/" + messageSendTestReply
			assert.Equal(t, []string{chat, parent, chat, parent}, f.beeper.requests)
			_, err = f.store.LiveBeeperDraftContext(t.Context(), f.source.ID, messageSendTestChat)
			assert.ErrorIs(t, err, store.ErrBeeperDraftNotFound)
		})
	}
}

func TestBeeperReplyChatUnavailable(t *testing.T) {
	for _, requested := range []string{"reply", "thread"} {
		t.Run(requested, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			f.beeper.chatStatus = http.StatusServiceUnavailable
			id := f.archiveReplyMessage(t, messageSendTestReply)
			const body = "First\nSecond\n"
			file := messageSendAttachment(t)
			sendArgs := []string{"--body", body, "--file", file, "--reply-to", strconv.FormatInt(id, 10)}
			previewArgs := []string{"--json"}
			if requested == "thread" {
				sendArgs = append(sendArgs, "--require-thread")
				previewArgs = append(previewArgs, "--require-thread")
			}
			send, _, err := f.run(t, api.CLIRunRequest{}, sendArgs...)
			assertBeeperDraftCode(t, err, "draft_required")
			assert.Equal(t, file, send.File)
			data, err := f.preview(t, nil, id, previewArgs...)
			require.NoError(t, err)
			var preview messageSendOutput
			require.NoError(t, json.Unmarshal([]byte(data), &preview))
			for _, output := range []messageSendOutput{preview, send} {
				assert.Equal(t, "draft_required", output.Status)
				assert.Equal(t, "chat_lookup_failed", output.Reason)
				require.NotNil(t, output.Body)
				assert.Equal(t, body, *output.Body)
				require.NotNil(t, output.Placement)
				assert.Equal(t, requested, output.Placement.Requested)
				assert.Nil(t, output.Placement.Reply)
				assert.Nil(t, output.Placement.Thread)
			}
			require.NotEmpty(t, f.beeper.requests)
			for _, request := range f.beeper.requests {
				assert.Equal(t, "GET /v1/chats/"+messageSendTestChat, request)
			}
		})
	}
}
