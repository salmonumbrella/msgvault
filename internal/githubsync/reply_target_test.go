package githubsync

import (
	"database/sql"
	"encoding/json/jsontext"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func archiveReplyFixture(t *testing.T, thread threadState, messages []threadMessage) (*store.Store, map[string]int64) {
	t.Helper()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	keys := make([]string, len(messages))
	for i, m := range messages {
		keys[i] = m.key
		if m.sent.IsZero() {
			messages[i].sent = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		}
	}
	writer := messageimport.NewWriter(st, source, messageimport.WithSenderIdentifierType("github"))
	_, err = archiveMessages(ctx, writer, thread, "Example", messages)
	require.NoError(t, err)
	ids, err := st.MessageExistsBatchContext(ctx, source.ID, keys)
	require.NoError(t, err)
	require.Len(t, ids, len(keys))
	return st, ids
}

func TestReplyTargetRejectsConflictingEvidence(t *testing.T) {
	for _, tc := range []struct{ thread, key, kind, raw string }{
		{"123#8extra", "issue:20", "github_thread", `{"id":20,"number":8}`},
		{"0123#8", "issue:20", "github_thread", `{"id":20,"number":8}`},
		{"0#8", "issue:20", "github_thread", `{"id":20,"number":8}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":9}`},
		{"123#8", "issue:20", "github_comment", `{"id":20,"number":8}`},
		{"123#8", "comment:023", "github_comment", `{"id":23,"event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":24,"event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":"23","event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"reviewed"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"event":"commented"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"commented","issue_url":"https://example.test/repos/org/repo/issues/9"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"path":"file","pull_request_url":"https://example.test/repos/org/repo/pulls/9"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"path":"file","in_reply_to_id":null}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"path":"file","in_reply_to_id":0}`},
		{"D1", "discussion:D2", "github_thread", `{"id":"D2"}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C2","replies":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":[]}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":false,"pageInfo":{"hasNextPage":false,"endCursor":null}}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":[]}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":[],"pageInfo":{}}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":null}`},
		{"D1", "comment:23", "github_comment", `{"id":23,"event":"commented"}`},
		{"123#8", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{}}`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			// Use the conversation key verbatim, including malformed REST keys.
			st, ids := archiveReplyFixture(t, threadState{Discussion: true, NodeID: tc.thread}, []threadMessage{
				{key: tc.key, kind: tc.kind, body: "Example", raw: jsontext.Value(tc.raw)},
			})
			got, err := ResolveReplyTarget(t.Context(), st, ids[tc.key])
			require.Error(t, err)
			assert.Zero(t, got)
		})
	}
}

func TestReplyTargetArchiveIdentity(t *testing.T) {
	ctx := t.Context()
	st, ids := archiveReplyFixture(t, threadState{RepoID: 123, Number: 8}, []threadMessage{
		{key: "issue:20", kind: "github_thread", body: "Opening", raw: jsontext.Value(`{"id":20,"number":8}`)},
	})
	id := ids["issue:20"]
	saved, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	for _, field := range []string{"platform", "source_identifier", "external_message_id", "external_conversation_id", "provider_metadata"} {
		changed := strings.Replace(saved.String, `"`+field+`"`, `"missing"`, 1)
		require.NoError(t, st.SetMessageMetadataContext(ctx, id, sql.NullString{String: changed, Valid: true}))
		_, err = ResolveReplyTarget(ctx, st, id)
		assert.Error(t, err, field)
	}
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, saved))
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	require.NoError(t, st.MarkMessageDeletedBySourceMessageID(ctx, source.ID, false, "issue:20"))
	_, err = ResolveReplyTarget(ctx, st, id)
	assert.ErrorIs(t, err, store.ErrMessageNotFound)
}

func TestReplyTargetUnfollowedIssueOrPR(t *testing.T) {
	ctx := t.Context()
	thread := threadState{RepoID: 123, Number: 8}
	st, ids := archiveReplyFixture(t, thread, []threadMessage{
		{key: "issue:20", kind: "github_thread", body: "Opening", raw: jsontext.Value(`{"id":20,"number":8}`)},
	})
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	for _, closedAt := range []time.Time{{}, time.Now().Add(-24 * time.Hour)} {
		thread.ClosedAt = closedAt
		require.NoError(t, unfollow(ctx, st, source.ID, thread))
		got, err := ResolveReplyTarget(ctx, st, ids["issue:20"])
		require.ErrorContains(t, err, "deleted or inaccessible")
		assert.Zero(t, got)
	}

	thread.ClosedAt = time.Now().Add(-closedFollowWindow - time.Hour)
	require.NoError(t, unfollow(ctx, st, source.ID, thread))
	got, err := ResolveReplyTarget(ctx, st, ids["issue:20"])
	require.NoError(t, err)
	assert.Equal(t, "top-level timeline comment", got.Destination)
}

func TestReplyTargetRejectsInvalidThreadState(t *testing.T) {
	ctx := t.Context()
	st, ids := archiveReplyFixture(t, threadState{Discussion: true, NodeID: "D1"}, []threadMessage{
		{key: "discussion:D1", kind: "github_thread", body: "Opening", raw: jsontext.Value(`{"id":"D1"}`)},
	})
	id := ids["discussion:D1"]
	rows, err := st.GetArchivedMessagesSummariesByIDsContext(ctx, []int64{id})
	require.NoError(t, err)
	require.Len(t, rows, 1)
	for _, raw := range []string{`null`, `{"github_v1":null}`, `{"github_v2":{}}`, `{"github_v1":{},"github_v2":{}}`} {
		require.NoError(t, st.SetConversationMetadataContext(ctx, rows[0].ConversationID, sql.NullString{String: raw, Valid: true}))
		got, err := ResolveReplyTarget(ctx, st, id)
		require.ErrorContains(t, err, "invalid archived GitHub thread metadata")
		assert.Zero(t, got)
	}
}

func TestInlineReplyRequiresCheckedThreadToBePullRequest(t *testing.T) {
	ctx := t.Context()
	thread := threadState{RepoID: 123, Number: 8, CheckedAt: time.Now().UTC()}
	st, ids := archiveReplyFixture(t, thread, []threadMessage{
		{key: "review_comment:23", kind: "github_comment", body: "Example", raw: jsontext.Value(`{"id":23,"path":"file"}`)},
	})
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	require.NoError(t, saveThread(ctx, st, source.ID, thread))
	got, err := ResolveReplyTarget(ctx, st, ids["review_comment:23"])
	require.Error(t, err)
	assert.Zero(t, got)

	thread.PullRequest = true
	require.NoError(t, saveThread(ctx, st, source.ID, thread))
	got, err = ResolveReplyTarget(ctx, st, ids["review_comment:23"])
	require.NoError(t, err)
	assert.Equal(t, "reply to inline review comment 23", got.Destination)
}
