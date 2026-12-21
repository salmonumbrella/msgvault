package githubsync

import (
	"database/sql"
	"encoding/json/jsontext"
	"fmt"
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
	title := "Example"
	if !thread.Discussion {
		title = fmt.Sprintf("Org/Repo#%d Example", thread.Number)
	}
	return archiveTitledReplyFixture(t, thread, title, messages)
}

func archiveTitledReplyFixture(t *testing.T, thread threadState, title string, messages []threadMessage) (*store.Store, map[string]int64) {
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
	_, err = archiveMessages(ctx, writer, thread, title, messages)
	require.NoError(t, err)
	ids, err := st.MessageExistsBatchContext(ctx, source.ID, keys)
	require.NoError(t, err)
	require.Len(t, ids, len(keys))
	return st, ids
}

const (
	timelineCommentURLPrefix = `{"id":23,"event":"commented","issue_url":"https://example.test/repos/org/repo/issues/8","url":"https://example.test/repos/org/`
	inlineCommentURLPrefix   = `{"id":23,"pull_request_review_id":21,"pull_request_url":"https://example.test/repos/org/repo/pulls/8","url":"https://example.test/repos/org/`
)

func TestReplyTargetRejectsConflictingEvidence(t *testing.T) {
	for _, tc := range []struct{ thread, key, kind, raw string }{
		{"123#8extra", "issue:20", "github_thread", `{"id":20,"number":8}`},
		{"0123#8", "issue:20", "github_thread", `{"id":20,"number":8}`},
		{"0#8", "issue:20", "github_thread", `{"id":20,"number":8}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":8,"pull_request":{"url":"https://example.test/repos/org/repo/pulls/9"}}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":8,"pull_request":{"url":"https://example.test/repos/org/other/pulls/8"}}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":8,"pull_request":{"url":"https://example.test/pulls/8"}}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":8,"pull_request":{"url":null}}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":9}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":8,"repository_url":"https://example.test/repos/other/project"}`},
		{"123#8", "issue:20", "github_thread", `{"id":20,"number":8,"repository_url":"https://example.test/repositories/456"}`},
		{"123#8", "comment:23", "github_comment", timelineCommentURLPrefix + `repo/issues/comments/24"}`},
		{"123#8", "review_comment:23", "github_comment", inlineCommentURLPrefix + `repo/pulls/comments/24"}`},
		{"123#8", "comment:23", "github_comment", timelineCommentURLPrefix + `repo/pulls/comments/23"}`},
		{"123#8", "review_comment:23", "github_comment", inlineCommentURLPrefix + `repo/issues/comments/23"}`},
		{"123#8", "comment:23", "github_comment", timelineCommentURLPrefix + `other/issues/comments/23"}`},
		{"123#8", "review_comment:23", "github_comment", inlineCommentURLPrefix + `other/pulls/comments/23"}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"commented","issue_url":"https://example.test/repos/other/project/issues/8"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"pull_request_url":"https://example.test/repos/org/other/pulls/8"}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"commented","pull_request_url":"https://example.test/repos/org/repo/pulls/8"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"issue_url":"https://example.test/repos/org/repo/issues/8"}`},
		{"123#8", "issue:20", "github_comment", `{"id":20,"number":8}`},
		{"123#8", "comment:023", "github_comment", `{"id":23,"event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":24,"event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":"23","event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"reviewed"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"event":"commented"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"path":"file"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":0}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"event":"commented"}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"commented","issue_url":"https://example.test/repos/org/repo/issues/9"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"pull_request_url":"https://example.test/repos/org/repo/pulls/9"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"pull_request_url":"https://example.test/repositories/456/pulls/8"}`},
		{"123#8", "comment:23", "github_comment", `{"id":23,"event":"commented","issue_url":"https://example.test/repositories/456/issues/8"}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"in_reply_to_id":null}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"pull_request_review_id":21,"in_reply_to_id":0}`},
		{"D 1", "discussion:D 1", "github_thread", `{"id":"D 1"}`},
		{"D1", "discussion_comment:C\t1", "github_comment", `{"id":"C\t1","replies":{"nodes":[],"pageInfo":{}}}`},
		{"D1", "discussion:D2", "github_thread", `{"id":"D2"}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C2","replies":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":[]}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"pageInfo":{"hasNextPage":false,"endCursor":null}}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":false,"pageInfo":{"hasNextPage":false,"endCursor":null}}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":[]}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":[],"pageInfo":false}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":null}`},
		{"D1", "comment:23", "github_comment", `{"id":23,"event":"commented"}`},
		{"123#8", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":{"nodes":[],"pageInfo":{"hasNextPage":false,"endCursor":null}}}`},
	} {
		t.Run(tc.key, func(t *testing.T) {
			var thread threadState
			switch tc.thread {
			case "123#8":
				thread = threadState{RepoID: 123, Number: 8}
			case "0#8":
				thread = threadState{Number: 8}
			default:
				// Preserve the node ID or malformed key without numeric formatting.
				thread = threadState{Discussion: true, NodeID: tc.thread}
			}
			st, ids := archiveReplyFixture(t, thread, []threadMessage{
				{key: tc.key, kind: tc.kind, body: "Example", raw: jsontext.Value(tc.raw)},
			})
			got, err := ResolveReplyTarget(t.Context(), st, ids[tc.key])
			require.Error(t, err)
			assert.Zero(t, got)
		})
	}
}

func TestReplyTargetOpening(t *testing.T) {
	const issue = `{"id":20,"number":8,"repository_url":"https://example.test/repos/org/repo",`
	const pr = issue + `"pull_request":{"url":"https://example.test/repos/org/repo/pulls/8"},`
	for _, tc := range []struct {
		name        string
		pullRequest bool
		raw         string
		valid       bool
	}{
		{"numeric", false, issue + `"url":"https://example.test/repositories/123/issues/8"}`, true},
		{"PR issue URL", true, pr + `"url":"https://example.test/repos/org/repo/issues/8"}`, true},
		{"PR pull URL", true, pr + `"url":"https://example.test/repos/org/repo/pulls/8"}`, true},
		{"wrong repository", false, issue + `"url":"https://example.test/repositories/456/issues/8"}`, false},
		{"wrong name", false, issue + `"url":"https://example.test/repos/org/other/issues/8"}`, false},
		{"wrong number", true, pr + `"url":"https://example.test/repos/org/repo/issues/9"}`, false},
		{"issue with pull URL", false, issue + `"url":"https://example.test/repos/org/repo/pulls/8"}`, false},
		{"null URL", false, issue + `"url":null}`, false},
		{"checked issue", false, pullRequestOpening, false},
		{"checked PR", true, `{"id":20,"number":8}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			thread := threadState{RepoID: 123, Number: 8, CheckedAt: time.Now().UTC(), PullRequest: tc.pullRequest}
			st, ids := archiveReplyFixture(t, thread, []threadMessage{
				{key: "issue:20", kind: "github_thread", body: "Opening", raw: jsontext.Value(tc.raw)},
			})
			source, err := st.GetOrCreateSourceContext(t.Context(), SourceType, "1")
			require.NoError(t, err)
			require.NoError(t, saveThread(t.Context(), st, source.ID, thread))
			got, err := ResolveReplyTarget(t.Context(), st, ids["issue:20"])
			if tc.valid {
				require.NoError(t, err)
				assert.Equal(t, "top-level timeline comment", got.Destination)
			} else {
				require.Error(t, err)
				assert.Zero(t, got)
			}
		})
	}
}

func TestReplyTargetManagedOwner(t *testing.T) {
	st, ids := archiveTitledReplyFixture(t, threadState{RepoID: 123, Number: 8}, "octo_corp/repo#8 Change", []threadMessage{
		{key: "comment:23", kind: "github_comment", body: "Timeline", raw: jsontext.Value(`{"id":23,"event":"commented","issue_url":"https://example.test/repos/octo_corp/repo/issues/8"}`)},
		{key: "review_comment:23", kind: "github_comment", body: "Inline", raw: jsontext.Value(`{"id":23,"pull_request_review_id":21,"pull_request_url":"https://example.test/repos/octo_corp/repo/pulls/8"}`)},
	})
	for key, want := range map[string]string{
		"comment:23":        "top-level timeline comment",
		"review_comment:23": "reply to inline review comment 23",
	} {
		t.Run(key, func(t *testing.T) {
			got, err := ResolveReplyTarget(t.Context(), st, ids[key])
			require.NoError(t, err)
			assert.Equal(t, want, got.Destination)
		})
	}
}

func TestReplyTargetMatchingRepositoryURLs(t *testing.T) {
	// Keep the provider ID exact beyond float64 integer precision.
	const key = "review_comment:9007199254740993"
	st, ids := archiveReplyFixture(t, threadState{RepoID: 123, Number: 8}, []threadMessage{
		{key: "issue:20", kind: "github_thread", body: "Opening", raw: jsontext.Value(`{"id":20,"number":8,"repository_url":"https://example.test/repos/org/repo"}`)},
		{key: "comment:23", kind: "github_comment", body: "Example", raw: jsontext.Value(timelineCommentURLPrefix + `repo/issues/comments/23"}`)},
		{key: "review_comment:23", kind: "github_comment", body: "Example", raw: jsontext.Value(inlineCommentURLPrefix + `repo/pulls/comments/23"}`)},
		{key: key, kind: "github_comment", body: "Example", raw: jsontext.Value(`{"id":9007199254740993,"pull_request_review_id":21,"pull_request_url":"https://example.test/repositories/123/pulls/8"}`)},
	})
	got, err := ResolveReplyTarget(t.Context(), st, ids[key])
	require.NoError(t, err)
	assert.Equal(t, "reply to inline review comment 9007199254740993", got.Destination)
	got, err = ResolveReplyTarget(t.Context(), st, ids["comment:23"])
	require.NoError(t, err)
	assert.Equal(t, "top-level timeline comment", got.Destination)
	got, err = ResolveReplyTarget(t.Context(), st, ids["review_comment:23"])
	require.NoError(t, err)
	assert.Equal(t, "reply to inline review comment 23", got.Destination)
	got, err = ResolveReplyTarget(t.Context(), st, ids["issue:20"])
	require.NoError(t, err)
	assert.Equal(t, "top-level timeline comment", got.Destination)
}

func TestReplyTargetIgnoresDiscussionChildren(t *testing.T) {
	const key = "discussion_comment:C1"
	st, ids := archiveReplyFixture(t, threadState{Discussion: true, NodeID: "D1"}, []threadMessage{
		{key: key, kind: "github_comment", body: "Example", raw: jsontext.Value(`{"id":"C1","replies":{"nodes":[{"id":"","body":42}],"pageInfo":{}}}`)},
	})
	got, err := ResolveReplyTarget(t.Context(), st, ids[key])
	require.NoError(t, err)
	assert.Equal(t, "reply to Discussion comment C1", got.Destination)
}

func TestReplyTargetArchiveIdentity(t *testing.T) {
	ctx := t.Context()
	thread := threadState{RepoID: 123, Number: 8}
	st, ids := archiveReplyFixture(t, thread, []threadMessage{
		{key: "issue:20", kind: "github_thread", body: "Opening", raw: jsontext.Value(`{"id":20,"number":8}`)},
	})
	id := ids["issue:20"]
	saved, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	for _, field := range []string{"platform", "source_identifier", "external_message_id", "external_conversation_id", "provider_metadata"} {
		changed := strings.Replace(saved.String, `"`+field+`"`, `"missing"`, 1)
		require.NoError(t, st.SetMessageMetadataContext(ctx, id, sql.NullString{String: changed, Valid: true}))
		_, err = ResolveReplyTarget(ctx, st, id)
		require.Error(t, err, field)
	}
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, saved))
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	for _, closedAt := range []time.Time{{}, time.Now().Add(-24 * time.Hour)} {
		thread.ClosedAt = closedAt
		require.NoError(t, unfollow(ctx, st, source.ID, thread))
		got, err := ResolveReplyTarget(ctx, st, id)
		require.ErrorContains(t, err, "deleted or inaccessible")
		assert.Zero(t, got)
	}

	thread.ClosedAt = time.Now().Add(-closedFollowWindow - time.Hour)
	require.NoError(t, unfollow(ctx, st, source.ID, thread))
	got, err := ResolveReplyTarget(ctx, st, id)
	require.NoError(t, err)
	assert.Equal(t, "top-level timeline comment", got.Destination)
	require.NoError(t, st.MarkMessageDeletedBySourceMessageID(ctx, source.ID, false, "issue:20"))
	_, err = ResolveReplyTarget(ctx, st, id)
	require.ErrorIs(t, err, store.ErrMessageNotFound)

	for _, tc := range []struct{ platform, account string }{{messageimport.SourceType, "2"}, {SourceType, "login"}} {
		other, err := st.GetOrCreateSourceContext(ctx, tc.platform, tc.account)
		require.NoError(t, err)
		write, err := messageimport.NewWriter(st, other).Write(ctx, messageimport.ImportedMessage{
			ExternalID: "post", MessageType: "message",
			Conversation: messageimport.MessageImportConversation{ExternalID: "thread", Title: "Example"},
			Sender:       messageimport.MessageImportSender{Name: "Author"},
			SentAt:       "2026-01-01T00:00:00Z", BodyMarkdown: "Opening",
		})
		require.NoError(t, err)
		got, err := ResolveReplyTarget(ctx, st, write.MessageID)
		require.ErrorContains(t, err, "no valid archived GitHub account")
		assert.Zero(t, got)
	}
}

func TestReplyTargetRejectsInvalidThreadState(t *testing.T) {
	ctx := t.Context()
	thread := threadState{Discussion: true, NodeID: "D1"}
	st, ids := archiveReplyFixture(t, thread, discussionOverflowMessages(t))
	for key, want := range map[string]string{
		"discussion:D1":         "top-level Discussion comment",
		"discussion_comment:C1": "reply to Discussion comment C1",
		"discussion_comment:C4": "reply to Discussion comment C4",
	} {
		got, err := ResolveReplyTarget(ctx, st, ids[key])
		require.NoError(t, err)
		assert.Equal(t, ReplyTarget{AccountID: 1, DiscussionID: "D1", MessageKey: key, Destination: want}, got)
	}
	for _, key := range []string{"discussion_comment:C2", "discussion_comment:C3"} {
		_, err := ResolveReplyTarget(ctx, st, ids[key])
		require.ErrorContains(t, err, "top-level Discussion comment")
	}
	id := ids["discussion:D1"]
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	require.NoError(t, unfollow(ctx, st, source.ID, thread))
	target, err := ResolveReplyTarget(ctx, st, id)
	require.ErrorContains(t, err, "deleted or inaccessible")
	assert.Zero(t, target)
	require.NoError(t, saveThread(ctx, st, source.ID, thread))
	target, err = ResolveReplyTarget(ctx, st, id)
	require.NoError(t, err)
	assert.Equal(t, "top-level Discussion comment", target.Destination)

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

func TestReplyTargetUnverifiedRepository(t *testing.T) {
	opening := strings.Replace(pullRequestOpening, `"repository_url":"https://api.github.com/repos/org/repo",`, "", 1)
	title, messages := pullRequestReviewMessages(t, opening)
	require.Equal(t, "#8 Change", title)
	st, ids := archiveTitledReplyFixture(t, threadState{RepoID: 123, Number: 8}, title, messages)
	for _, key := range []string{"issue:20", "comment:23", "review_comment:23"} {
		got, err := ResolveReplyTarget(t.Context(), st, ids[key])
		require.ErrorContains(t, err, "supported reply target", key)
		assert.Zero(t, got)
	}
}

func TestReplyTargetPullRequest(t *testing.T) {
	ctx := t.Context()
	thread := threadState{RepoID: 123, Number: 8}
	title, messages := pullRequestReviewMessages(t, pullRequestOpening)
	st, ids := archiveTitledReplyFixture(t, thread, title, messages)
	for key, want := range map[string]string{
		"issue:20":          "top-level timeline comment",
		"comment:23":        "top-level timeline comment",
		"review_comment:23": "reply to inline review comment 23",
	} {
		got, err := ResolveReplyTarget(ctx, st, ids[key])
		require.NoError(t, err)
		assert.Equal(t, ReplyTarget{AccountID: 1, RepoID: 123, Number: 8, MessageKey: key, Destination: want}, got)
	}
	for _, key := range []string{"review:21", "event:22", "review_comment:25"} {
		require.Contains(t, ids, key)
		got, err := ResolveReplyTarget(ctx, st, ids[key])
		require.Error(t, err)
		assert.Zero(t, got)
	}

	// A review ID still identifies an inline comment when its path is absent.
	id := ids["review_comment:23"]
	saved, err := st.GetMessageMetadataContext(ctx, id)
	require.NoError(t, err)
	saved.String = strings.Replace(saved.String, `"path"`, `"missing"`, 1)
	require.NoError(t, st.SetMessageMetadataContext(ctx, id, saved))
	thread.CheckedAt = time.Now().UTC()
	source, err := st.GetOrCreateSourceContext(ctx, SourceType, "1")
	require.NoError(t, err)
	require.NoError(t, saveThread(ctx, st, source.ID, thread))
	got, err := ResolveReplyTarget(ctx, st, id)
	require.Error(t, err)
	assert.Zero(t, got)

	thread.PullRequest = true
	require.NoError(t, saveThread(ctx, st, source.ID, thread))
	got, err = ResolveReplyTarget(ctx, st, id)
	require.NoError(t, err)
	assert.Equal(t, "reply to inline review comment 23", got.Destination)
}
