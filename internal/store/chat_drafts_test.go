package store_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func allowChatDraft(string, string) ([]string, error) { return []string{}, nil }

func TestChatDraftLifecycleKeepsDraftsOutOfArchive(t *testing.T) {
	st := testutil.NewTestStore(t)
	for _, provider := range []string{"slack", "teams", "discord"} {
		t.Run(provider, func(t *testing.T) {
			assertions, requirements := assert.New(t), require.New(t)
			source, err := st.GetOrCreateSource(provider, provider+"-account")
			requirements.NoError(err)
			conversationID, err := st.EnsureConversationWithType(source.ID, provider+"-conversation", "channel", "General")
			requirements.NoError(err)
			messageID, err := st.UpsertMessage(&store.Message{
				SourceID: source.ID, ConversationID: conversationID,
				SourceMessageID: provider + "-message", MessageType: "chat",
			})
			requirements.NoError(err)
			before, err := st.GetStatsContext(t.Context())
			requirements.NoError(err)

			created, err := st.CreateChatDraftContext(t.Context(), conversationID, messageID, "hello", allowChatDraft)
			requirements.NoError(err)
			assertions.Equal(int64(1), created.Revision)
			assertions.Equal(source.ID, created.SourceID)
			assertions.Equal(provider+"-conversation", created.SourceConversationID)
			assertions.Equal(provider+"-message", created.ReplyToSourceMessageID)

			listed, err := st.ListChatDraftsContext(t.Context(), conversationID, allowChatDraft)
			requirements.NoError(err)
			assertions.Equal([]store.ChatDraft{created}, listed)

			edited, err := st.UpdateChatDraftContext(t.Context(), created.DraftID, 1, "")
			requirements.NoError(err)
			assertions.Equal(int64(2), edited.Revision)
			assertions.Empty(edited.Body)
			_, err = st.UpdateChatDraftContext(t.Context(), created.DraftID, 1, "stale")
			requirements.ErrorIs(err, store.ErrChatDraftRevisionConflict)
			requirements.ErrorIs(st.DeleteChatDraftContext(t.Context(), created.DraftID, 1), store.ErrChatDraftRevisionConflict)
			unchanged, err := st.GetChatDraftContext(t.Context(), created.DraftID)
			requirements.NoError(err)
			assertions.Equal(edited, unchanged)

			requirements.NoError(st.DeleteChatDraftContext(t.Context(), created.DraftID, 2))
			_, err = st.GetChatDraftContext(t.Context(), created.DraftID)
			requirements.ErrorIs(err, store.ErrChatDraftNotFound)
			after, err := st.GetStatsContext(t.Context())
			requirements.NoError(err)
			before.DatabaseSize, after.DatabaseSize = 0, 0
			assertions.Equal(before, after)
		})
	}
}

func TestChatDraftCreateRejectsWrongDestination(t *testing.T) {
	assertions, requirements := assert.New(t), require.New(t)
	st := testutil.NewTestStore(t)
	slack, err := st.GetOrCreateSource("slack", "slack-account")
	requirements.NoError(err)
	slackConversation, err := st.EnsureConversationWithType(slack.ID, "C1", "channel", "one")
	requirements.NoError(err)
	otherConversation, err := st.EnsureConversationWithType(slack.ID, "C2", "channel", "two")
	requirements.NoError(err)
	otherMessage, err := st.UpsertMessage(&store.Message{
		SourceID: slack.ID, ConversationID: otherConversation, SourceMessageID: "C2:10.000100", MessageType: "slack",
	})
	requirements.NoError(err)
	foreign, err := st.GetOrCreateSource("slack", "other")
	requirements.NoError(err)
	// Deliberately inconsistent archive row: the destination conversation matches,
	// so only the message's foreign source can disqualify it.
	foreignMessage, err := st.UpsertMessage(&store.Message{
		SourceID: foreign.ID, ConversationID: slackConversation, SourceMessageID: "C1:10.000100", MessageType: "slack",
	})
	requirements.NoError(err)
	mail, err := st.GetOrCreateSource("imap", "you@example.com")
	requirements.NoError(err)
	mailConversation, err := st.EnsureConversationWithType(mail.ID, "thread", "email_thread", "mail")
	requirements.NoError(err)

	_, err = st.CreateChatDraftContext(t.Context(), slackConversation, otherMessage, "x", allowChatDraft)
	requirements.ErrorIs(err, store.ErrChatDraftInvalidDestination)
	_, err = st.CreateChatDraftContext(t.Context(), slackConversation, foreignMessage, "x", allowChatDraft)
	requirements.ErrorIs(err, store.ErrChatDraftInvalidDestination)
	_, err = st.CreateChatDraftContext(t.Context(), mailConversation, 0, "x", allowChatDraft)
	requirements.ErrorIs(err, store.ErrChatDraftUnsupportedSource)
	_, err = st.CreateChatDraftContext(t.Context(), 0, 0, "x", allowChatDraft)
	requirements.ErrorIs(err, store.ErrChatDraftInvalidDestination)
	listed, err := st.ListChatDraftsContext(t.Context(), slackConversation, allowChatDraft)
	requirements.NoError(err)
	assertions.Empty(listed)
}

func TestChatDraftSlackThreadRepair(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("slack", "workspace")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(source.ID, "C1", "channel", "General")
	require.NoError(t, err)
	const selected = "C1:12.000200"
	child, err := st.UpsertMessageContext(ctx, &store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: selected, MessageType: "slack"})
	require.NoError(t, err)
	require.NoError(t, st.UpsertMessageRawWithFormatContext(ctx, child, []byte("{"), "slack_json"))
	draft, err := st.CreateChatDraftContext(ctx, conv, child, "reply", allowChatDraft)
	require.NoError(t, err)
	assert.Empty(t, draft.SlackThreadTS)
	assert.Equal(t, selected, draft.ReplyToSourceMessageID)

	// A repaired link is sufficient when the selected payload is absent.
	_, err = st.DB().ExecContext(ctx, "DELETE FROM message_raw WHERE message_id = $1", child)
	require.NoError(t, err)
	_, err = st.UpsertMessageContext(ctx, &store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "C1:10.000100", MessageType: "slack"})
	require.NoError(t, err)
	require.NoError(t, st.SetReplyToContext(ctx, source.ID, selected, "C1:10.000100"))
	draft.SlackThreadTS = "10.000100"
	got, err := st.GetChatDraftContext(ctx, draft.DraftID)
	require.NoError(t, err)
	assert.Equal(t, draft, got)
	listed, err := st.ListChatDraftsContext(ctx, conv, allowChatDraft)
	require.NoError(t, err)
	assert.Equal(t, []store.ChatDraft{draft}, listed)
	edited, err := st.UpdateChatDraftContext(ctx, draft.DraftID, 1, "edited")
	require.NoError(t, err)
	draft.Body, draft.Revision = "edited", 2
	checkSlackDraftRelink(t, st, child, draft, edited)

	_, err = st.DB().ExecContext(ctx, "DELETE FROM messages WHERE id = $1", child)
	require.NoError(t, err)
	draft.SlackThreadTS = ""
	listed, err = st.ListChatDraftsContext(ctx, conv, allowChatDraft)
	require.NoError(t, err)
	assert.Equal(t, []store.ChatDraft{draft}, listed)
	edited, err = st.UpdateChatDraftContext(ctx, draft.DraftID, 2, "still here")
	require.NoError(t, err)
	assert.Empty(t, edited.SlackThreadTS)
	assert.Equal(t, selected, edited.ReplyToSourceMessageID)
}

func checkSlackDraftRelink(t *testing.T, st *store.Store, child int64, draft, edited store.ChatDraft) {
	t.Helper()
	assert.Equal(t, draft, edited)
	ctx := t.Context()
	// A reimport updates the selected reply before repairing its old link.
	corrected, err := st.UpsertMessageContext(ctx, &store.Message{
		SourceID: draft.SourceID, ConversationID: draft.ConversationID, SourceMessageID: "C1:11.000100", MessageType: "slack",
	})
	require.NoError(t, err)
	const reply = `{"ts":"12.000200","thread_ts":"11.000100"}`
	draft.SlackThreadTS = ""
	for _, tc := range []struct{ name, raw string }{
		{"corrupt selected payload", "{"},
		{"oversized corrected reply", reply + strings.Repeat(" ", 1<<20)},
		{"broadcast self", `{"ts":"12.000200","subtype":"thread_broadcast","thread_ts":"12.000200"}`},
	} {
		require.NoError(t, st.UpsertMessageRawWithFormatContext(ctx, child, []byte(tc.raw), "slack_json"))
		got, err := st.GetChatDraftContext(ctx, draft.DraftID)
		require.NoError(t, err)
		assert.Equal(t, draft, got, tc.name)
	}

	require.NoError(t, st.UpsertMessageRawWithFormatContext(ctx, child, []byte(reply), "slack_json"))
	got, err := st.GetChatDraftContext(ctx, draft.DraftID)
	require.NoError(t, err)
	assert.Equal(t, draft, got)

	require.NoError(t, st.SetMessageReplyContext(ctx, child, corrected))
	draft.SlackThreadTS = "11.000100"
	got, err = st.GetChatDraftContext(ctx, draft.DraftID)
	require.NoError(t, err)
	assert.Equal(t, draft, got)
}

func TestChatDraftSlackRawEvidence(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("slackdump", "export")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(source.ID, "C1", "channel", "General")
	require.NoError(t, err)
	id, err := st.UpsertMessageContext(ctx, &store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: "C1:12.000200", MessageType: "slack"})
	require.NoError(t, err)
	const reply = "C1:13.000300"
	child, err := st.UpsertMessageContext(ctx, &store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: reply, MessageType: "slack"})
	require.NoError(t, err)
	require.NoError(t, st.SetMessageReplyContext(ctx, child, id))
	linked, err := st.CreateChatDraftContext(ctx, conv, child, "reply", allowChatDraft)
	require.NoError(t, err)
	const top = `{"ts":"12.000200"}`
	oversized := top + strings.Repeat(" ", 1<<20)
	for _, tc := range []struct{ name, raw, want, wantLinked string }{
		{"missing", "", "12.000200", "12.000200"},
		{"reply without stored parent", `{"ts":"12.000200","thread_ts":"10.000100"}`, "10.000100", ""},
		{"earlier fraction", `{"ts":"12.000200","thread_ts":"0012.000199999999999999999"}`, "0012.000199999999999999999", ""},
		{"same instant different spelling", `{"ts":"12.000200","thread_ts":"012.0002"}`, "", ""},
		{"later raw root", `{"ts":"12.000200","thread_ts":"100.000300"}`, "", ""},
		{"top", top, "12.000200", "12.000200"},
		{"self", `{"ts":"12.000200","thread_ts":"12.000200"}`, "12.000200", "12.000200"},
		{"broadcast missing root", `{"ts":"12.000200","subtype":"thread_broadcast"}`, "", ""},
		{"broadcast empty root", `{"ts":"12.000200","subtype":"thread_broadcast","thread_ts":""}`, "", ""},
		{"broadcast self", `{"ts":"12.000200","subtype":"thread_broadcast","thread_ts":"12.000200"}`, "", ""},
		{"broadcast before root", `{"ts":"12.000200","subtype":"thread_broadcast","thread_ts":"10.000100"}`, "10.000100", ""},
		{"different selection", `{"ts":"12.000201","thread_ts":"10.000100"}`, "", ""},
		{"invalid root", `{"ts":"12.000200","thread_ts":"10.1e2"}`, "", ""},
		{"null root", `{"ts":"12.000200","thread_ts":null}`, "", ""},
		{"wrong format", top, "", ""},
		{"corrupt zlib", top, "", ""},
		{"oversized compressed", oversized, "", ""},
		{"oversized plain", oversized, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.raw != "" {
				format := "slack_json"
				if tc.name == "wrong format" {
					format = "mime"
				}
				require.NoError(t, st.UpsertMessageRawWithFormatContext(ctx, id, []byte(tc.raw), format))
				var updateErr error
				switch tc.name {
				case "oversized plain":
					_, updateErr = st.DB().ExecContext(ctx, "UPDATE message_raw SET raw_data = $1, compression = NULL WHERE message_id = $2", []byte(tc.raw), id)
				case "corrupt zlib":
					_, updateErr = st.DB().ExecContext(ctx, "UPDATE message_raw SET raw_data = $1 WHERE message_id = $2", []byte(tc.raw), id)
				}
				require.NoError(t, updateErr)
			}
			draft, err := st.CreateChatDraftContext(ctx, conv, id, "reply", allowChatDraft)
			require.NoError(t, err)
			assert.Equal(t, tc.want, draft.SlackThreadTS)
			assert.Equal(t, "C1:12.000200", draft.ReplyToSourceMessageID)
			got, err := st.GetChatDraftContext(ctx, linked.DraftID)
			require.NoError(t, err)
			assert.Equal(t, tc.wantLinked, got.SlackThreadTS)
			assert.Equal(t, reply, got.ReplyToSourceMessageID)
		})
	}
}

func TestChatDraftSlackIncomingReplies(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("slack", "workspace")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(src.ID, "C1", "channel", "General")
	require.NoError(t, err)
	message := func(native string) int64 {
		t.Helper()
		id, err := st.UpsertMessageContext(ctx, &store.Message{
			SourceID: src.ID, ConversationID: conv, SourceMessageID: native, MessageType: "slack",
		})
		require.NoError(t, err)
		return id
	}
	root := message("C1:12.000200")
	draft, err := st.CreateChatDraftContext(ctx, conv, root, "reply", allowChatDraft)
	require.NoError(t, err)

	// Keep the invalid links in place when a valid reply finally arrives.
	for _, tc := range []struct {
		reply string
		raw   string
		want  string
	}{
		{"C1:12.000199", "", ""},
		{"C1:12.0002000", "", ""},
		{"C12:12.000201", "", ""},
		{"C1:13.bad", "", ""},
		// Reimport corrects the reply's raw root before repairing its old link.
		{"C1:12.000201", `{"ts":"12.000201","thread_ts":"10.000100"}`, ""},
		{"C1:12.000200000000000001", "", "12.000200"},
		{"C1:12.000200000000000001", `{"ts":"12.000200000000000001","thread_ts":"12.000200"}`, "12.000200"},
	} {
		id := message(tc.reply)
		require.NoError(t, st.SetMessageReplyContext(ctx, id, root))
		if tc.raw != "" {
			require.NoError(t, st.UpsertMessageRawWithFormatContext(ctx, id, []byte(tc.raw), "slack_json"))
		}
		got, err := st.GetChatDraftContext(ctx, draft.DraftID)
		require.NoError(t, err)
		assert.Equal(t, tc.want, got.SlackThreadTS, tc.reply)
	}
}

func TestChatDraftSlackLinkBoundaries(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("slack", "workspace")
	require.NoError(t, err)
	other, err := st.GetOrCreateSource("slack", "other")
	require.NoError(t, err)
	conv, err := st.EnsureConversationWithType(src.ID, "C1", "channel", "General")
	require.NoError(t, err)
	elsewhere, err := st.EnsureConversationWithType(src.ID, "C12", "channel", "Other")
	require.NoError(t, err)
	message := func(source, conversation int64, native string) int64 {
		id, err := st.UpsertMessageContext(ctx, &store.Message{SourceID: source, ConversationID: conversation, SourceMessageID: native, MessageType: "slack"})
		require.NoError(t, err)
		return id
	}
	child := message(src.ID, conv, "C1:12.000200")
	for _, foreign := range []int64{
		// Match the conversation deliberately to isolate the incoming reply source check.
		message(other.ID, conv, "C1:13.000300"),
		message(src.ID, elsewhere, "C12:13.000300"),
	} {
		require.NoError(t, st.SetMessageReplyContext(ctx, foreign, child))
	}
	unlinked, err := st.CreateChatDraftContext(ctx, conv, child, "reply", allowChatDraft)
	require.NoError(t, err)
	assert.Empty(t, unlinked.SlackThreadTS)

	badTimestamp := message(src.ID, conv, "C1:12.bad")
	require.NoError(t, st.SetMessageReplyContext(ctx, badTimestamp, child))
	invalid, err := st.CreateChatDraftContext(ctx, conv, badTimestamp, "reply", allowChatDraft)
	require.NoError(t, err)
	assert.Empty(t, invalid.SlackThreadTS)
	intermediate := checkSlackDraftIntermediate(t, st, src.ID, conv, message)

	// Keep the selection free of raw evidence so only the link determines the root.
	for _, tc := range []struct {
		name string
		root int64
		want string
	}{
		{"valid earlier root", message(src.ID, conv, "C1:9.000100"), "9.000100"},
		{"intermediate", intermediate, ""},
		// Keep the channel prefix and vary only one ownership field at a time.
		{"other source", message(other.ID, conv, "C1:10.000100"), ""},
		{"other conversation", message(src.ID, elsewhere, "C1:10.000101"), ""},
		{"invalid timestamp", message(src.ID, conv, "C1:10.bad"), ""},
		{"later linked root", message(src.ID, conv, "C1:12.000201"), ""},
	} {
		require.NoError(t, st.SetMessageReplyContext(ctx, child, tc.root))
		draft, err := st.CreateChatDraftContext(ctx, conv, child, "reply", allowChatDraft)
		require.NoError(t, err)
		assert.Equal(t, "C1:12.000200", draft.ReplyToSourceMessageID)
		assert.Equal(t, tc.want, draft.SlackThreadTS, tc.name)
	}
}

func checkSlackDraftIntermediate(t *testing.T, st *store.Store, source, conv int64, message func(int64, int64, string) int64) int64 {
	t.Helper()
	ctx := t.Context()
	intermediate := message(source, conv, "C1:11.000100")
	require.NoError(t, st.SetMessageReplyContext(ctx, intermediate, message(source, conv, "C1:10.000100")))
	// The unlinked selection names an archived reply as its root.
	const selected = "C1:14.000400"
	rawOnly := message(source, conv, selected)
	require.NoError(t, st.UpsertMessageRawWithFormatContext(ctx, rawOnly,
		[]byte(`{"ts":"14.000400","thread_ts":"11.000100"}`), "slack_json"))
	draft, err := st.CreateChatDraftContext(ctx, conv, rawOnly, "reply", allowChatDraft)
	require.NoError(t, err)
	assert.Empty(t, draft.SlackThreadTS)
	assert.Equal(t, selected, draft.ReplyToSourceMessageID)
	return intermediate
}
