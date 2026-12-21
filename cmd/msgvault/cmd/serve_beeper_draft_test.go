package cmd

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

const beeperDraftTestChat = "!chat:beeper.local"

// fakeBeeperDrafts models Beeper Desktop's composer: setting text over a
// draft is refused with 409, and accepted text comes back formatted.
type fakeBeeperDrafts struct {
	mu       sync.Mutex
	account  string
	draft    string // raw JSON value of the chat's draft field
	requests int
	patches  int
	failText bool // answer 500 to the next text write without applying it
}

func (f *fakeBeeperDrafts) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++
	if r.URL.Path != "/v1/chats/"+beeperDraftTestChat || r.Header.Get("Authorization") != "Bearer test-token" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	if r.Method == http.MethodPatch {
		f.patches++
		var body struct {
			Draft *struct {
				Text string `json:"text"`
			} `json:"draft"`
		}
		data, _ := io.ReadAll(r.Body)
		if json.Unmarshal(data, &body) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch {
		case body.Draft == nil:
			f.draft = "null"
		case f.failText:
			f.failText = false
			w.WriteHeader(http.StatusInternalServerError)
			return
		case f.draft != "null":
			w.WriteHeader(http.StatusConflict)
			return
		default:
			formatted, err := json.Marshal(map[string]string{"text": "<p>" + body.Draft.Text + "</p>"})
			if err != nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			f.draft = string(formatted)
		}
	}
	_, _ = io.WriteString(w, `{"id":"`+beeperDraftTestChat+`","accountID":"`+f.account+`","draft":`+f.draft+`}`)
}

func (f *fakeBeeperDrafts) set(draft string, failText bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.draft, f.failText = draft, failText
}

func (f *fakeBeeperDrafts) current() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.draft
}

func (f *fakeBeeperDrafts) counts() (int, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests, f.patches
}

type beeperDraftFixture struct {
	store   *store.Store
	source  *store.Source
	beeper  *fakeBeeperDrafts
	adapter *storeAPIAdapter
}

func newBeeperDraftFixture(t *testing.T) beeperDraftFixture {
	t.Helper()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("beeper", "whatsapp")
	require.NoError(t, err)
	_, err = st.EnsureConversationWithType(source.ID, beeperDraftTestChat, "channel", "Chat")
	require.NoError(t, err)
	fake := &fakeBeeperDrafts{account: source.Identifier, draft: "null"}
	server := httptest.NewServer(fake)
	t.Cleanup(server.Close)
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	cfg.Beeper.URL = server.URL
	require.NoError(t, beeper.SaveToken(cfg.TokensDir(), "test-token"))
	adapter := &storeAPIAdapter{
		store: st, config: cfg, logger: testLoggerValue(),
		beeperDraftPolicy: []config.GmailDraftSource{{SourceID: source.ID, Enabled: true}},
	}
	return beeperDraftFixture{store: st, source: source, beeper: fake, adapter: adapter}
}

func (f beeperDraftFixture) run(t *testing.T, grant *agentgrant.Grant, args ...string) (beeperDraftOutput, error) {
	t.Helper()
	args = append(args, "--json")
	var events []api.CLIRunEvent
	emit := func(event api.CLIRunEvent) error {
		events = append(events, event)
		return nil
	}
	req := api.CLIRunRequest{Args: args, Grant: grant}
	var err error
	if args[0] == api.CLIRunDraftComposeCommand {
		err = f.adapter.runCLIComposeDraft(t.Context(), req, emit)
	} else {
		err = f.adapter.runCLIDraftLifecycle(t.Context(), req, emit)
	}
	var output beeperDraftOutput
	if len(events) > 0 {
		require.NoError(t, json.Unmarshal([]byte(events[len(events)-1].Data), &output))
	}
	return output, err
}

func (f beeperDraftFixture) create(t *testing.T, grant *agentgrant.Grant, body string) (beeperDraftOutput, error) {
	t.Helper()
	return f.run(t, grant, api.CLIRunDraftComposeCommand, "--source-id", strconv.FormatInt(f.source.ID, 10),
		"--to", beeperDraftTestChat, "--body", body)
}

func (f beeperDraftFixture) edit(t *testing.T, draft beeperDraftOutput, body string) (beeperDraftOutput, error) {
	t.Helper()
	return f.run(t, nil, api.CLIRunDraftEditCommand, draft.DraftID, "--revision", strconv.FormatInt(draft.Revision, 10), "--body", body)
}

func assertBeeperDraftCode(t *testing.T, err error, code string) {
	t.Helper()
	var coded *api.CLIRunCodedError
	require.ErrorAs(t, err, &coded)
	assert.Equal(t, code, coded.Code)
}

func TestBeeperDraftWritesCheckTheComposerFirst(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f := newBeeperDraftFixture(t)

	created, err := f.create(t, nil, "hello")
	require.NoError(err)
	assert.Equal("created", created.Status)
	assert.Equal("not_applicable", created.RecipientProvenanceStatus)
	assert.Equal(int64(1), created.Revision)
	require.NotNil(created.Content)
	assert.Equal("<p>hello</p>", *created.Content)

	_, err = f.create(t, nil, "again")
	assertBeeperDraftCode(t, err, "draft_exists")

	edited, err := f.edit(t, created, "second")
	require.NoError(err)
	assert.Equal(int64(2), edited.Revision)
	assert.Equal("<p>second</p>", *edited.Content)

	// Text typed in Beeper is never replaced or cleared.
	f.beeper.set(`{"text":"typed in Beeper"}`, false)
	_, patchesBefore := f.beeper.counts()
	_, err = f.edit(t, edited, "third")
	assertBeeperDraftCode(t, err, "draft_conflict")
	_, err = f.run(t, nil, api.CLIRunDraftDeleteCommand, edited.DraftID, "--revision", "2")
	assertBeeperDraftCode(t, err, "draft_conflict")
	_, patchesAfter := f.beeper.counts()
	assert.Equal(patchesBefore, patchesAfter)

	// An interrupted edit stays pending until Beeper shows how it ended.
	f.beeper.set(`{"text":"<p>second</p>"}`, true)
	pending, err := f.edit(t, edited, "third")
	assertBeeperDraftCode(t, err, "remote_unknown")
	assert.Equal(store.BeeperDraftOperationEdit, pending.PendingOperation)
	assert.Equal("third", pending.CandidateContent)
	retried, err := f.edit(t, edited, "third")
	require.NoError(err)
	assert.Equal(int64(3), retried.Revision)
	assert.Equal("<p>third</p>", *retried.Content)
	assert.Empty(retried.PendingOperation)

	deleted, err := f.run(t, nil, api.CLIRunDraftDeleteCommand, retried.DraftID, "--revision", "3")
	require.NoError(err)
	assert.Equal("discarded", deleted.Lifecycle)
	assert.Equal("null", f.beeper.current())

	recreated, err := f.create(t, nil, "fresh")
	require.NoError(err)
	assert.NotEqual(created.DraftID, recreated.DraftID)
	requestsBefore, _ := f.beeper.counts()
	got, err := f.run(t, nil, api.CLIRunDraftGetCommand, recreated.DraftID)
	require.NoError(err)
	assert.Equal("<p>fresh</p>", *got.Content)
	requestsAfter, _ := f.beeper.counts()
	assert.Equal(requestsBefore, requestsAfter)
}

func TestBeeperDraftDelegatedLifecycle(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f := newBeeperDraftFixture(t)
	grant := &agentgrant.Grant{
		ID:          "beeper-grant",
		Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate, agentgrant.PermissionDraftEdit, agentgrant.PermissionDraftDelete},
		Sources:     []agentgrant.SourceRef{{Type: "beeper", Identifier: f.source.Identifier}},
	}
	created, err := f.create(t, grant, "hello")
	require.NoError(err)
	edited, err := f.run(t, grant, api.CLIRunDraftEditCommand, created.DraftID, "--revision", "1", "--body", "edited")
	require.NoError(err)
	assert.JSONEq(`{"text":"<p>edited</p>"}`, f.beeper.current())
	loaded, err := f.run(t, grant, api.CLIRunDraftGetCommand, created.DraftID)
	require.NoError(err)
	require.NotNil(loaded.Content)
	assert.Equal("<p>edited</p>", *loaded.Content)
	_, err = f.run(t, grant, api.CLIRunDraftDeleteCommand, created.DraftID, "--revision", strconv.FormatInt(edited.Revision, 10))
	require.NoError(err)
	assert.Equal("null", f.beeper.current())
}

func TestBeeperDraftDeleteOnlyResponses(t *testing.T) {
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			f := newBeeperDraftFixture(t)
			created, err := f.create(t, nil, "owner draft")
			require.NoError(err)
			grant := &agentgrant.Grant{
				ID:          "delete-only",
				Permissions: []agentgrant.Permission{agentgrant.PermissionDraftDelete},
				Sources:     []agentgrant.SourceRef{{Type: "beeper", Identifier: f.source.Identifier}},
			}
			run := func(status string, args ...string) error {
				t.Helper()
				if format == "json" {
					args = append(args, "--json")
				}
				var output strings.Builder
				err := f.adapter.runCLIDraftLifecycle(t.Context(), api.CLIRunRequest{Args: args, Grant: grant}, func(event api.CLIRunEvent) error {
					output.WriteString(event.Data)
					return nil
				})
				assert.Contains(output.String(), created.DraftID)
				assert.NotContains(output.String(), "owner draft")
				if format == "json" {
					var got beeperDraftOutput
					require.NoError(json.Unmarshal([]byte(output.String()), &got))
					assert.Equal(status, got.Status)
					assert.Positive(got.Revision)
					assert.Nil(got.Content)
					assert.Empty(got.CandidateContent)
				} else {
					assert.Contains(output.String(), "status: "+status)
					assert.NotContains(output.String(), "content:")
				}
				return err
			}
			require.NoError(run("ok", api.CLIRunDraftGetCommand, created.DraftID))

			// An unconfirmed edit has both committed and candidate text to hide.
			_, err = f.store.ClaimBeeperDraftContext(t.Context(), created.DraftID, created.Revision, store.BeeperDraftOperationEdit, "pending owner draft")
			require.NoError(err)
			require.NoError(run("ok", api.CLIRunDraftGetCommand, created.DraftID))
			f.beeper.set(`{"text":"<p>pending owner draft</p>"}`, false)
			err = run("pending_operation", api.CLIRunDraftDeleteCommand, created.DraftID, "--revision", "1")
			assertBeeperDraftCode(t, err, "pending_operation")

			// Redaction must leave the stored text available to an editor.
			editor := *grant
			editor.Permissions = []agentgrant.Permission{agentgrant.PermissionDraftEdit}
			visible, err := f.run(t, &editor, api.CLIRunDraftGetCommand, created.DraftID)
			require.NoError(err)
			require.NotNil(visible.Content)
			assert.Equal("<p>owner draft</p>", *visible.Content)
			assert.Equal("pending owner draft", visible.CandidateContent)
			assert.Equal(store.BeeperDraftOperationEdit, visible.PendingOperation)

			f.beeper.set("null", false)
			require.NoError(run("deleted", api.CLIRunDraftDeleteCommand, created.DraftID, "--revision", "1"))
			require.NoError(run("already_discarded", api.CLIRunDraftDeleteCommand, created.DraftID, "--revision", "2"))
		})
	}
}

func TestBeeperDraftDelegatedDenialPrecedesProvider(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	f := newBeeperDraftFixture(t)
	created, err := f.create(t, nil, "hello")
	require.NoError(err)
	requestsBefore, _ := f.beeper.counts()

	other := &agentgrant.Grant{
		ID:          "beeper-grant",
		Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate, agentgrant.PermissionDraftEdit},
		Sources:     []agentgrant.SourceRef{{Type: "beeper", Identifier: "telegram"}},
	}
	_, err = f.create(t, other, "agent")
	assertBeeperDraftCode(t, err, "not_permitted")
	_, err = f.run(t, other, api.CLIRunDraftEditCommand, created.DraftID, "--revision", "1", "--body", "agent")
	assertBeeperDraftCode(t, err, "not_permitted")
	requestsAfter, _ := f.beeper.counts()
	assert.Equal(requestsBefore, requestsAfter)

	creator := &agentgrant.Grant{
		ID:          "beeper-grant",
		Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate},
		Sources:     []agentgrant.SourceRef{{Type: "beeper", Identifier: f.source.Identifier}},
	}
	_, err = f.run(t, creator, api.CLIRunDraftGetCommand, created.DraftID)
	assertBeeperDraftCode(t, err, "not_permitted")
	existing, err := f.create(t, creator, "agent")
	assertBeeperDraftCode(t, err, "draft_exists")
	assert.Equal(created.DraftID, existing.DraftID)
	assert.Nil(existing.Content)
}

func (f messageSendFixture) preview(t *testing.T, grant *agentgrant.Grant, parent int64, flags ...string) (string, error) {
	t.Helper()
	args := []string{"draft-compose", "--source-id", strconv.FormatInt(f.source.ID, 10), "--to", messageSendTestChat, "--body", "First\nSecond\n", "--reply-to", strconv.FormatInt(parent, 10)}
	var b strings.Builder
	err := f.adapter.runCLIComposeDraft(t.Context(), api.CLIRunRequest{Args: append(args, flags...), Grant: grant}, func(event api.CLIRunEvent) error { b.WriteString(event.Data); return nil })
	return b.String(), err
}

func TestBeeperReplyPreviewChain(t *testing.T) {
	for _, tc := range []struct{ name, raw, gap string }{
		{"root", `{"type":"TEXT"}`, ""},
		{"interrupted", "", "missing"},
		{"future", `{"type":"TEXT"}`, "missing"},
		{"deleted", `{"type":"TEXT"}`, "missing"},
		{"cycle", `{"linkedMessageID":"remote-original"}`, "cycle"},
		{"absent", `{"linkedMessageID":"private-ancestor"}`, "missing"},
		{"reaction", `{"type":"REACTION","linkedMessageID":"private-ancestor"}`, "missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMessageSendFixture(t, "direct_chat")
			root := f.archiveReplyMessage(t, "root")
			near := f.archiveReplyMessage(t, "near")
			parent := f.archiveReplyMessage(t, messageSendTestReply)
			require.NoError(t, f.store.SetMessageReplyContext(t.Context(), parent, near))
			require.NoError(t, f.store.UpsertMessageRawWithFormat(near, []byte(`{"linkedMessageID":"root"}`), "beeper_json"))
			if tc.raw != "" {
				format := "beeper_json"
				if tc.name == "future" {
					format = "beeper_future"
				}
				require.NoError(t, f.store.UpsertMessageRawWithFormat(root, []byte(tc.raw), format))
			}
			if tc.name == "deleted" {
				_, err := f.store.DB().ExecContext(t.Context(), f.store.Rebind("UPDATE messages SET deleted_from_source_at=CURRENT_TIMESTAMP WHERE id=?"), root)
				require.NoError(t, err)
			}
			data, err := f.preview(t, nil, parent, "--require-thread", "--json")
			require.NoError(t, err)
			var output messageSendOutput
			require.NoError(t, json.Unmarshal([]byte(data), &output))
			require.NotNil(t, output.Placement)
			require.NotNil(t, output.Body)
			assert.Equal(t, "First\nSecond\n", *output.Body)
			assert.Equal(t, "draft_required", output.Status)
			assert.Equal(t, "thread_not_fully_supported", output.Reason)
			assert.Equal(t, "thread", output.Placement.Requested)
			assert.Equal(t, parent, output.Placement.ParentID)
			assert.Equal(t, messageSendTestReply, output.ReplyToMessageID)
			assert.Equal(t, tc.gap, output.Placement.Gap)
			want := []beeperAncestor{{ID: near, MessageID: "near"}}
			if tc.name != "reaction" && tc.name != "deleted" {
				want = append(want, beeperAncestor{ID: root, MessageID: "root"})
			}
			assert.Equal(t, want, output.Placement.Ancestors)
			assert.NotContains(t, data, "private-ancestor")
			assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat, "GET /v1/chats/" + messageSendTestChat + "/messages/" + messageSendTestReply}, f.beeper.requests)
			_, err = f.store.LiveBeeperDraftContext(t.Context(), f.source.ID, messageSendTestChat)
			assert.ErrorIs(t, err, store.ErrBeeperDraftNotFound)
		})
	}
}

func TestBeeperReplyPreviewTextAndValidation(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	id := f.archiveReplyMessage(t, messageSendTestReply)
	ancestor := f.archiveReplyMessage(t, "prior\x1b[31mred")
	require.NoError(t, f.store.SetMessageReplyContext(t.Context(), id, ancestor))
	_, err := f.preview(t, nil, id, "--validate-only")
	require.NoError(t, err)
	assert.Empty(t, f.beeper.requests)
	_, err = f.preview(t, nil, 999999, "--validate-only")
	assertBeeperDraftCode(t, err, "invalid_reply_target")
	assert.Empty(t, f.beeper.requests)
	data, err := f.preview(t, nil, id, "--require-thread=false")
	require.NoError(t, err)
	for _, want := range []string{"status: preview", "requested: reply", "parent: ", "(remote-original)", "(priorred)", "reply level: 2", "thread level: 1", "First\nSecond"} {
		assert.Contains(t, data, want)
	}
	assert.NotContains(t, data, "\x1b")
}

func TestBeeperReplyPreviewSenderScope(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	grant := &agentgrant.Grant{Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate}, Sources: []agentgrant.SourceRef{{ID: f.source.ID, Type: "beeper", Identifier: messageSendTestAccount, IncomingSenderKeys: []string{"allowed@example.test"}}}}
	hidden := f.archiveReplyMessage(t, "hidden-parent")
	data, err := f.preview(t, grant, hidden, "--json")
	require.Error(t, err)
	assert.Empty(t, data)
	assert.Empty(t, f.beeper.requests)
	sender, err := f.store.EnsureParticipant("allowed@example.test", "", "example.test")
	require.NoError(t, err)
	id, err := f.store.PersistMessageContext(t.Context(), &store.MessagePersistData{
		Message:    &store.Message{SourceID: f.source.ID, ConversationID: f.conversationID, SourceMessageID: messageSendTestReply, MessageType: "beeper", SentAt: sql.NullTime{Time: messageSendTestSentAt, Valid: true}},
		Recipients: []store.RecipientSet{{Type: "from", ParticipantIDs: []int64{sender}, EmailAddresses: []string{"allowed@example.test"}}},
	})
	require.NoError(t, err)
	require.NoError(t, f.store.UpsertMessageRawWithFormat(id, []byte(`{"linkedMessageID":"hidden-parent"}`), "beeper_json"))
	for _, resolved := range []bool{false, true} {
		if resolved {
			require.NoError(t, f.store.SetMessageReplyContext(t.Context(), id, hidden))
		}
		data, err = f.preview(t, grant, id, "--json")
		require.NoError(t, err)
		assert.NotContains(t, data, "hidden-parent")
		var output messageSendOutput
		require.NoError(t, json.Unmarshal([]byte(data), &output))
		require.NotNil(t, output.Placement)
		assert.Empty(t, output.Placement.Ancestors)
		assert.Equal(t, "missing", output.Placement.Gap)
	}
}

func TestBeeperReplyArguments(t *testing.T) {
	for _, flags := range [][]string{
		{"--reply-to="}, {"--reply-to=1", "--require-thread="},
		{"--require-thread"}, {"--reply-to=1", "--require-thread=bad"}, {"--reply-to=1", "--require-thread", "--require-thread=false"}, {"--reply-to=1", "--reply-to=2"},
	} {
		base := []string{"--source-id=1", "--to=chat", "--body=hi"}
		args := slices.Concat(base, flags)
		_, err := parseDraftComposeArgs(append([]string{"draft-compose"}, args...))
		assertBeeperDraftCode(t, err, "invalid_args")
		_, err = parseMessageSendArgs(append([]string{"message", "send"}, args...))
		assertBeeperDraftCode(t, err, "invalid_args")
	}
	for _, flag := range []string{"--reply-to=2", "--require-thread=false"} {
		_, err := parseDraftForwardArgs([]string{"draft-forward", "1", "--source-id=1", "--to=to@example.test", flag})
		assertBeeperDraftCode(t, err, "invalid_args")
	}
	_, err := parseDraftComposeArgs([]string{"draft-compose", "--conversation=2", "--reply-to=1", "--require-thread"})
	assertBeeperDraftCode(t, err, "invalid_args")
}

func TestBeeperReplyGroupPreview(t *testing.T) {
	f := newMessageSendFixture(t, "group_chat")
	f.beeper.chatType = "group"
	id := f.archiveReplyMessage(t, messageSendTestReply)
	data, err := f.preview(t, nil, id, "--json")
	require.NoError(t, err)
	var output messageSendOutput
	require.NoError(t, json.Unmarshal([]byte(data), &output))
	assert.Equal(t, "draft_required", output.Status)
	assert.Equal(t, "chat_not_direct", output.Reason)
	require.NotNil(t, output.Placement)
	require.NotNil(t, output.Placement.Reply)
	require.NotNil(t, output.Placement.Thread)
	assert.Equal(t, 2, *output.Placement.Reply)
	assert.Equal(t, 1, *output.Placement.Thread)
	assert.Equal(t, []string{"GET /v1/chats/" + messageSendTestChat}, f.beeper.requests)
}

func TestBeeperReplyCobraForwarding(t *testing.T) {
	for _, tc := range []struct {
		name        string
		flags, want []string
	}{
		{"decimal", []string{"--reply-to", "010", "--require-thread"}, []string{"--reply-to=010", "--require-thread=true"}},
		{"explicit true", []string{"--reply-to=10", "--require-thread=true"}, []string{"--reply-to=10", "--require-thread=true"}},
		{"explicit false", []string{"--reply-to=010", "--require-thread=false"}, []string{"--reply-to=010", "--require-thread=false"}},
		{"empty flag", []string{"--reply-to=10", "--require-thread="}, []string{"--reply-to=10", "--require-thread="}},
		{"empty parent", []string{"--reply-to="}, []string{"--reply-to="}},
		{"duplicate parent", []string{"--reply-to=10", "--reply-to=12"}, []string{"--reply-to=10", "--reply-to=12"}},
		{"conflicting flags", []string{"--reply-to=10", "--require-thread", "--require-thread=false"}, []string{"--reply-to=10", "--require-thread=true", "--require-thread=false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := &cobra.Command{Use: "msgvault"}
			message := &cobra.Command{Use: "message"}
			send, compose := newMessageSendCommand(), newDraftComposeCommand()
			root.AddCommand(message, compose)
			message.AddCommand(send)
			for _, command := range []*cobra.Command{send, compose} {
				require.NoError(t, command.ParseFlags(tc.flags))
				args, err := daemonCLIArgsFromCobra(command, nil)
				require.NoError(t, err)
				path := []string{"draft-compose"}
				if command == send {
					path = []string{"message", "send"}
				}
				assert.Equal(t, append(path, tc.want...), args)
			}
		})
	}
}

func TestBeeperReplyReassignedIDs(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	parent := f.archiveReplyMessage(t, "old-parent")
	ancestor := f.archiveReplyMessage(t, "42")
	unrelated := f.archiveReplyMessage(t, "43")
	require.NoError(t, f.store.UpsertMessageRawWithFormat(parent, []byte(`{"linkedMessageID":"42"}`), "beeper_json"))
	_, err := f.store.ApplyBeeperReanchor(t.Context(), f.source.ID, store.BeeperReanchorApply{
		SyncStateJSON: `{}`, Rekeys: []store.BeeperMessageRekey{
			{MessageID: parent, NewSourceMessageID: messageSendTestReply},
			{MessageID: ancestor, NewSourceMessageID: "43"},
			{MessageID: unrelated, NewSourceMessageID: "42"},
		},
	})
	require.NoError(t, err)
	preview := func() *beeperPlacement {
		t.Helper()
		data, err := f.preview(t, nil, parent, "--json")
		require.NoError(t, err)
		var output messageSendOutput
		require.NoError(t, json.Unmarshal([]byte(data), &output))
		require.NotNil(t, output.Placement)
		return output.Placement
	}
	stale := preview()
	assert.Empty(t, stale.Ancestors)
	assert.Equal(t, "missing", stale.Gap)
	require.NoError(t, f.store.UpsertMessageRawWithFormat(parent, []byte(`{"linkedMessageID":"43"}`), "beeper_json"))
	require.NoError(t, f.store.UpsertMessageRawWithFormat(ancestor, []byte(`{"type":"TEXT"}`), "beeper_json"))
	fresh := preview()
	assert.Equal(t, []beeperAncestor{{ID: ancestor, MessageID: "43"}}, fresh.Ancestors)
	assert.Empty(t, fresh.Gap)
}

func TestBeeperReplyPartialReanchor(t *testing.T) {
	f := newMessageSendFixture(t, "direct_chat")
	parent := f.archiveReplyMessage(t, "old-parent")
	ancestor := f.archiveReplyMessage(t, "old-ancestor")
	require.NoError(t, f.store.SetMessageReplyContext(t.Context(), parent, ancestor))
	_, err := f.store.ApplyBeeperReanchor(t.Context(), f.source.ID, store.BeeperReanchorApply{
		SyncStateJSON: "{}", Rekeys: []store.BeeperMessageRekey{{MessageID: parent, NewSourceMessageID: messageSendTestReply}},
	})
	require.NoError(t, err)

	_, err = f.preview(t, nil, ancestor, "--json")
	assertBeeperDraftCode(t, err, "invalid_reply_target")
	_, _, err = f.run(t, api.CLIRunRequest{}, "--body", "Yes", "--reply-to", strconv.FormatInt(ancestor, 10))
	assertBeeperDraftCode(t, err, "invalid_reply_target")
	assert.Empty(t, f.beeper.requests)

	data, err := f.preview(t, nil, parent, "--json")
	require.NoError(t, err)
	assert.NotContains(t, data, "msgvault-invalidated:")
	var output messageSendOutput
	require.NoError(t, json.Unmarshal([]byte(data), &output))
	require.NotNil(t, output.Placement)
	assert.Empty(t, output.Placement.Ancestors)
	assert.Equal(t, "missing", output.Placement.Gap)
}
