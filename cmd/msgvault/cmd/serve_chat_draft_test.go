package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestChatDraftReplyIncomingSender(t *testing.T) {
	kind := "slack"
	requirements := require.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource(kind, "account@example.test")
	requirements.NoError(err)
	conversation, err := st.EnsureConversationWithType(source.ID, "channel", "channel", "Synthetic")
	requirements.NoError(err)
	messages := make(map[string]int64)
	for _, sender := range []string{"allowed", "denied", "missing"} {
		data := &store.MessagePersistData{Message: &store.Message{SourceID: source.ID, ConversationID: conversation, SourceMessageID: "provider-" + sender, MessageType: kind}}
		if sender != "missing" {
			participant, err := st.EnsureParticipant(sender+"@example.test", "", "example.test")
			requirements.NoError(err)
			data.Recipients = []store.RecipientSet{{Type: "from", ParticipantIDs: []int64{participant}, EmailAddresses: []string{sender + "@example.test"}}}
		}
		id, err := st.PersistMessageContext(t.Context(), data)
		requirements.NoError(err)
		messages[sender] = id
	}
	adapter := &storeAPIAdapter{store: st}
	for _, tc := range []struct {
		name, sender   string
		keys           []string
		owner, allowed bool
	}{
		{"allowed", "allowed", []string{"allowed@example.test"}, false, true},
		{"denied", "denied", []string{"allowed@example.test"}, false, false},
		{"missing", "missing", []string{"allowed@example.test"}, false, false},
		{"unrestricted", "denied", nil, false, true},
		{"owner", "denied", nil, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertions, requirements := assert.New(t), require.New(t)
			var before int
			requirements.NoError(st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM chat_drafts").Scan(&before))
			var grant *agentgrant.Grant
			if !tc.owner {
				grant = &agentgrant.Grant{Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate}, Sources: []agentgrant.SourceRef{{ID: source.ID, Type: source.SourceType, Identifier: source.Identifier, IncomingSenderKeys: tc.keys}}}
			}
			var output strings.Builder
			req := api.CLIRunRequest{Grant: grant, Args: []string{api.CLIRunDraftComposeCommand, "--conversation", strconv.FormatInt(conversation, 10), "--reply-to", strconv.FormatInt(messages[tc.sender], 10), "--body", "reply", "--json"}}
			err := adapter.runCLIComposeDraft(t.Context(), req, func(event api.CLIRunEvent) error { output.WriteString(event.Data); return nil })
			if tc.allowed {
				requirements.NoError(err)
				assertions.Contains(output.String(), "provider-"+tc.sender)
			} else {
				requirements.Error(err)
				assertions.Equal("not_permitted", err.Error())
				assertions.Empty(output.String())
				var after int
				requirements.NoError(st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM chat_drafts").Scan(&after))
				assertions.Equal(before, after)
			}
		})
	}
}

func draftCommandRunner(t *testing.T, st *store.Store) func(...string) (string, error) {
	t.Helper()

	server := httptest.NewServer(api.NewServerWithOptions(api.ServerOptions{
		Config: &config.Config{HomeDir: t.TempDir()}, Store: &storeAPIAdapter{store: st}, Logger: slog.New(slog.DiscardHandler),
	}).Router())
	t.Cleanup(server.Close)
	testCtx := configureRemoteDaemonForTest(t, server.URL)
	return func(args ...string) (string, error) {
		root := &cobra.Command{Use: "msgvault"}
		root.SetContext(testCtx)
		root.AddCommand(newDraftComposeCommand(), newDraftGetCommand(), newDraftEditCommand(), newDraftDeleteCommand(), newDraftRecoverCommand())
		silenceUsageInRunE(root)
		var stdout, stderr bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		root.SetArgs(args)
		if err := root.ExecuteContext(testCtx); err != nil {
			return stdout.String() + stderr.String(), fmt.Errorf("%v: %w", args, err)
		}
		return stdout.String() + stderr.String(), nil
	}
}

func TestChatDraftThroughDraftCommands(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("slack", "slack-account")
	require.NoError(err)
	conversationID, err := st.EnsureConversationWithType(source.ID, "C1", "channel", "General")
	require.NoError(err)
	conversation := strconv.FormatInt(conversationID, 10)
	run := draftCommandRunner(t, st)
	createdJSON, err := run("draft-compose", "--conversation", conversation, "--body", "hello", "--json")
	require.NoError(err)
	var created chatDraftOutput
	require.NoError(json.Unmarshal([]byte(createdJSON), &created))
	assert.Equal("msgvault", created.Location)
	assert.Equal("C1", created.SourceConversationID)
	assert.Equal("not_applicable", created.RecipientProvenanceStatus)
	listJSON, err := run("draft-get", "--conversation", conversation, "--json")
	require.NoError(err)
	var listed []chatDraftOutput
	require.NoError(json.Unmarshal([]byte(listJSON), &listed))
	created.Status = "ok"
	created.draftRecipientAdvisory = draftRecipientAdvisory{}
	assert.Equal([]chatDraftOutput{created}, listed)
	text, err := run("draft-get", created.DraftID)
	require.NoError(err)
	assert.Contains(text, "location=msgvault draft="+created.DraftID+" revision=1")

	_, err = run("draft-edit", created.DraftID, "--revision", "1", "--body", "edited")
	require.NoError(err)
	stale, err := run("draft-delete", created.DraftID, "--revision", "1")
	require.Error(err)
	assert.Contains(stale, "revision_mismatch")
	recovered, err := run("draft-recover", created.DraftID, "--revision", "2")
	require.Error(err)
	assert.Contains(recovered, "not_supported")
	_, err = run("draft-delete", created.DraftID, "--revision", "2")
	require.NoError(err)
	listJSON, err = run("draft-get", "--conversation", conversation, "--json")
	require.NoError(err)
	assert.JSONEq("[]", listJSON)
}

func TestChatDraftDelegatedGrantIsSourceScoped(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	st := testutil.NewTestStore(t)
	granted, err := st.GetOrCreateSource("slack", "granted")
	require.NoError(err)
	other, err := st.GetOrCreateSource("discord", "other")
	require.NoError(err)
	grantedConversation, err := st.EnsureConversationWithType(granted.ID, "C1", "channel", "granted")
	require.NoError(err)
	otherConversation, err := st.EnsureConversationWithType(other.ID, "D1", "channel", "other")
	require.NoError(err)
	adapter := &storeAPIAdapter{store: st}
	grant := &agentgrant.Grant{
		ID: "chat-grant", Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate},
		Sources: []agentgrant.SourceRef{{Type: granted.SourceType, Identifier: granted.Identifier}},
	}
	run := func(args ...string) (string, error) {
		var out strings.Builder
		emit := func(event api.CLIRunEvent) error { out.WriteString(event.Data); return nil }
		req := api.CLIRunRequest{Args: args, Grant: grant}
		runner := adapter.runCLIDraftLifecycle
		if args[0] == api.CLIRunDraftComposeCommand {
			runner = adapter.runCLIComposeDraft
		}
		err := runner(t.Context(), req, emit)
		return out.String(), err
	}

	createdJSON, err := run(api.CLIRunDraftComposeCommand, "--conversation", strconv.FormatInt(grantedConversation, 10), "--body", "ok", "--json")
	require.NoError(err)
	var created chatDraftOutput
	require.NoError(json.Unmarshal([]byte(createdJSON), &created))

	owned, err := st.CreateChatDraftContext(t.Context(), otherConversation, 0, "private", "", chatDraftAuthorizer(nil))
	require.NoError(err)
	for _, args := range [][]string{
		{api.CLIRunDraftComposeCommand, "--conversation", strconv.FormatInt(otherConversation, 10), "--body", "x"},
		{api.CLIRunDraftGetCommand, "--conversation", strconv.FormatInt(otherConversation, 10)},
		{api.CLIRunDraftGetCommand, owned.DraftID},
		{api.CLIRunDraftGetCommand, "chat-draft-missing"},
		{api.CLIRunDraftGetCommand, created.DraftID},
		{api.CLIRunDraftGetCommand, "--conversation", strconv.FormatInt(grantedConversation, 10)},
		{api.CLIRunDraftEditCommand, created.DraftID, "--revision", "1", "--body", "needs draft.edit"},
	} {
		out, err := run(args...)
		require.Error(err, args)
		assert.Equal("not_permitted", err.Error(), args)
		assert.Empty(out, args)
	}
	unchanged, err := st.ListChatDraftsContext(t.Context(), otherConversation, chatDraftAuthorizer(nil))
	require.NoError(err)
	assert.Len(unchanged, 1)
}

func TestChatDraftLifecycleRedactsBodyAndReplyParent(t *testing.T) {
	assertions, requirements := assert.New(t), require.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("slack", "slack-account")
	requirements.NoError(err)
	conversationID, err := st.EnsureConversationWithType(source.ID, "C1", "channel", "General")
	requirements.NoError(err)
	const nativeParentID = "private-parent"
	parentID, err := st.UpsertMessageContext(t.Context(), &store.Message{SourceID: source.ID, ConversationID: conversationID, SourceMessageID: nativeParentID, MessageType: "slack"})
	requirements.NoError(err)
	body := "private chat reply"
	draft, err := st.CreateChatDraftContext(t.Context(), conversationID, parentID, body, "", chatDraftAuthorizer(nil))
	requirements.NoError(err)
	grantFor := func(permission agentgrant.Permission) *agentgrant.Grant {
		return &agentgrant.Grant{
			ID: "chat-grant", Permissions: []agentgrant.Permission{permission},
			Sources: []agentgrant.SourceRef{{Type: source.SourceType, Identifier: source.Identifier}},
		}
	}
	adapter := &storeAPIAdapter{store: st}
	run := func(grant *agentgrant.Grant, args ...string) (string, error) {
		var output strings.Builder
		err := adapter.runCLIDraftLifecycle(t.Context(), api.CLIRunRequest{Args: args, Grant: grant}, func(event api.CLIRunEvent) error {
			output.WriteString(event.Data)
			return nil
		})
		return output.String(), err
	}

	withEdit, err := run(grantFor(agentgrant.PermissionDraftEdit), api.CLIRunDraftGetCommand, draft.DraftID, "--json")
	requirements.NoError(err)
	assertions.Contains(withEdit, body)
	assertions.Contains(withEdit, nativeParentID)
	scopedEdit := grantFor(agentgrant.PermissionDraftEdit)
	scopedEdit.Sources[0].IncomingSenderKeys = []string{"allowed@example.test"}
	for _, target := range [][]string{{draft.DraftID}, {"--conversation", strconv.FormatInt(conversationID, 10)}} {
		out, err := run(scopedEdit, append([]string{api.CLIRunDraftGetCommand, "--json"}, target...)...)
		requirements.NoError(err)
		assertions.Contains(out, draft.DraftID)
		assertions.Contains(out, body)
		assertions.NotContains(out, nativeParentID)
	}

	for _, tc := range []struct {
		name string
		args []string
		json bool
		list bool
	}{
		{name: "get text", args: []string{api.CLIRunDraftGetCommand, draft.DraftID}},
		{name: "get JSON", args: []string{api.CLIRunDraftGetCommand, draft.DraftID}, json: true},
		{name: "list text", args: []string{api.CLIRunDraftGetCommand, "--conversation", strconv.FormatInt(conversationID, 10)}, list: true},
		{name: "list JSON", args: []string{api.CLIRunDraftGetCommand, "--conversation", strconv.FormatInt(conversationID, 10)}, json: true, list: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert, require := assert.New(t), require.New(t)
			args := append([]string(nil), tc.args...)
			if tc.json {
				args = append(args, "--json")
			}
			got, err := run(grantFor(agentgrant.PermissionDraftDelete), args...)
			require.NoError(err)
			assert.NotContains(got, body)
			assert.Contains(got, draft.DraftID)
			if tc.json && tc.list {
				var outputs []chatDraftOutput
				require.NoError(json.Unmarshal([]byte(got), &outputs))
				require.Len(outputs, 1)
				assert.Empty(outputs[0].Body)
			} else if tc.json {
				var output chatDraftOutput
				require.NoError(json.Unmarshal([]byte(got), &output))
				assert.Empty(output.Body)
			}
		})
	}

	deleted, err := run(grantFor(agentgrant.PermissionDraftDelete), api.CLIRunDraftDeleteCommand, draft.DraftID, "--revision", "1", "--json")
	requirements.NoError(err)
	assertions.NotContains(deleted, body)
	var deletedJSON chatDraftOutput
	requirements.NoError(json.Unmarshal([]byte(deleted), &deletedJSON))
	assertions.Equal("deleted", deletedJSON.Status)
	assertions.Empty(deletedJSON.Body)
	_, err = st.GetChatDraftContext(t.Context(), draft.DraftID)
	requirements.Error(err)

	textDraft, err := st.CreateChatDraftContext(t.Context(), conversationID, 0, body, "", chatDraftAuthorizer(nil))
	requirements.NoError(err)
	deletedText, err := run(grantFor(agentgrant.PermissionDraftDelete), api.CLIRunDraftDeleteCommand, textDraft.DraftID, "--revision", "1")
	requirements.NoError(err)
	assertions.Contains(deletedText, textDraft.DraftID)
	assertions.NotContains(deletedText, body)
}

func TestChatDraftChatwootCommands(t *testing.T) {
	st := testutil.NewTestStore(t)
	run := draftCommandRunner(t, st)
	conversation := func(provider, identifier, key string) string {
		t.Helper()
		source, err := st.GetOrCreateSource(provider, identifier)
		require.NoError(t, err)
		id, err := st.EnsureConversationWithType(source.ID, key, "direct_chat", "Example")
		require.NoError(t, err)
		if provider == "chatwoot" {
			require.NoError(t, st.SetChatwootDestinationContext(t.Context(), id, store.ChatwootDestination{ContactID: 41, Channel: "Email\x1b[31m"}))
		}
		return strconv.FormatInt(id, 10)
	}
	const inbox = "https://chat.example.test/accounts/3/inboxes/7"
	id := conversation("chatwoot", inbox, "13")
	other := conversation("chatwoot", inbox, "14")
	conversationID, err := strconv.ParseInt(id, 10, 64)
	require.NoError(t, err)
	source, err := st.GetOrCreateSource("chatwoot", inbox)
	require.NoError(t, err)
	parent := func(key string) string {
		t.Helper()
		messageID, err := st.UpsertMessage(&store.Message{SourceID: source.ID, ConversationID: conversationID, SourceMessageID: key, MessageType: "chatwoot"})
		require.NoError(t, err)
		return strconv.FormatInt(messageID, 10)
	}
	first, second := parent("20"), parent("21")
	_, err = parseDraftComposeArgs([]string{"draft-compose", "--account", "sender@example.test", "--to", "user@example.test", "--body", "hello", "--audience", "customer"})
	var coded *api.CLIRunCodedError
	require.ErrorAs(t, err, &coded)
	require.ErrorContains(t, coded.Err, "--audience requires --conversation")
	for _, args := range [][]string{
		{"--conversation", id}, {"--conversation", id, "--audience="}, {"--conversation", id, "--audience", "public"},
		{"--conversation", id, "--audience", "private-note", "--audience", "customer"},
		{"--conversation", id, "--conversation", other, "--audience", "private-note"},
		{"--conversation", id, "--reply-to", first, "--reply-to", second, "--audience", "customer"},
		{"--conversation", conversation("slack", "account", "C1"), "--audience", "customer"},
		{"--conversation", conversation("chatwoot", inbox, "013"), "--audience", "customer"},
		{"--conversation", conversation("chatwoot", inbox+"/", "14"), "--audience", "customer"},
	} {
		_, err := run(append([]string{"draft-compose", "--body", "hello"}, args...)...)
		require.Error(t, err, args)
		_, err = run(append([]string{"draft-compose", "--body", "hello", "--validate-only"}, args...)...)
		require.Error(t, err, args)
	}
	otherDrafts, err := run("draft-get", "--conversation", other, "--json")
	require.NoError(t, err)
	assert.JSONEq(t, "[]", otherDrafts)
	for _, audience := range []string{"private-note", "customer"} {
		args := []string{"draft-compose", "--conversation", id, "--body", "hello", "--audience", audience}
		preview, err := run(append(args, "--validate-only")...)
		require.NoError(t, err)
		assert.Contains(t, preview, "validated: valid=true")
		assert.NotContains(t, preview, "contact=")
		empty, err := run("draft-get", "--conversation", id, "--json")
		require.NoError(t, err)
		assert.JSONEq(t, "[]", empty)
		raw, err := run(append(args, "--json")...)
		require.NoError(t, err)
		var d chatDraftOutput
		require.NoError(t, json.Unmarshal([]byte(raw), &d))
		assert.Equal(t, audience, d.Audience)
		assert.Equal(t, int64(3), d.AccountID)
		assert.Equal(t, int64(7), d.InboxID)
		assert.Equal(t, int64(41), d.ContactID)
		assert.Equal(t, "13", d.SourceConversationID)
		listed, err := run("draft-get", "--conversation", id, "--json")
		require.NoError(t, err)
		var drafts []chatDraftOutput
		require.NoError(t, json.Unmarshal([]byte(listed), &drafts))
		require.Len(t, drafts, 1)
		assert.Equal(t, audience, drafts[0].Audience)
		text, err := run("draft-get", d.DraftID)
		require.NoError(t, err)
		assert.Contains(t, text, "account=3 inbox=7 contact=41 channel=Email")
		assert.NotContains(t, text, "\x1b")
		edited, err := run("draft-edit", d.DraftID, "--revision", "1", "--body", "edited")
		require.NoError(t, err)
		assert.Contains(t, edited, "audience="+audience)
		_, err = run("draft-delete", d.DraftID, "--revision", "2")
		require.NoError(t, err)
	}
}

func TestChatDraftChatwootGrant(t *testing.T) {
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("chatwoot", "https://chat.example.test/accounts/3/inboxes/7")
	require.NoError(t, err)
	id, err := st.EnsureConversationWithType(source.ID, "13", "direct_chat", "Example")
	require.NoError(t, err)
	require.NoError(t, st.SetChatwootDestinationContext(t.Context(), id, store.ChatwootDestination{ContactID: 41, Channel: "Email"}))
	adapter := &storeAPIAdapter{store: st}
	grant := &agentgrant.Grant{Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate}, Sources: []agentgrant.SourceRef{{Type: source.SourceType, Identifier: source.Identifier, IncomingSenderKeys: []string{"allowed@example.test"}}}}
	var out strings.Builder
	emit := func(e api.CLIRunEvent) error { out.WriteString(e.Data); return nil }
	req := api.CLIRunRequest{Grant: grant, Args: []string{"draft-compose", "--conversation", strconv.FormatInt(id, 10), "--audience", "private-note", "--body", "hello", "--json"}}
	require.NoError(t, adapter.runCLIComposeDraft(t.Context(), req, emit))
	var d chatDraftOutput
	require.NoError(t, json.Unmarshal([]byte(out.String()), &d))
	require.NotEmpty(t, d.DraftID)
	assert.Equal(t, "hello", d.Body)
	assert.Zero(t, d.ContactID)
	assert.Empty(t, d.Channel)
	req.Args = []string{"draft-get", d.DraftID, "--json"}
	for _, p := range []agentgrant.Permission{agentgrant.PermissionDraftEdit, agentgrant.PermissionDraftDelete} {
		grant.Permissions = []agentgrant.Permission{p}
		if p == agentgrant.PermissionDraftDelete {
			grant.Sources[0].IncomingSenderKeys = nil
		}
		out.Reset()
		require.NoError(t, adapter.runCLIDraftLifecycle(t.Context(), req, emit))
		var got chatDraftOutput
		require.NoError(t, json.Unmarshal([]byte(out.String()), &got))
		require.Equal(t, d.DraftID, got.DraftID)
		assert.Zero(t, got.ContactID)
		assert.Empty(t, got.Channel)
	}
}
