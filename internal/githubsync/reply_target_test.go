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
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"path":"file","in_reply_to_id":null}`},
		{"123#8", "review_comment:23", "github_comment", `{"id":23,"path":"file","in_reply_to_id":0}`},
		{"D1", "discussion:D2", "github_thread", `{"id":"D2"}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C2","replies":{}}`},
		{"D1", "discussion_comment:C1", "github_comment", `{"id":"C1","replies":[]}`},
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
