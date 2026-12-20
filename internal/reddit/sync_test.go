package reddit

import (
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/search"
)

func pageJSON(after string, ids ...string) string {
	posts := make([]string, 0, len(ids))
	for _, id := range ids {
		extra := `"selftext":"subredditsync **post**"`
		switch id {
		case "a":
			extra = `"url":"https://example.com/story"`
		case "x":
			extra = `"removed_by_category":"moderator"`
		case "y":
			extra = `"selftext":"[deleted]"`
		}
		posts = append(posts, fmt.Sprintf(`{"kind":"t3","data":{"id":"%[1]s","name":"t3_%[1]s","subreddit":"Golang","title":"Post %[1]s","created_utc":1712345678.0,"author":"private_author","permalink":"/r/Golang/comments/%[1]s/post/",%[2]s}}`, id, extra))
	}
	return fmt.Sprintf(`{"kind":"Listing","data":{"after":%q,"children":[%s]}}`, after, strings.Join(posts, ","))
}

func TestRedditSubscriptionReplay(t *testing.T) {
	var first, second atomic.Value
	first.Store(pageJSON("t3_b", "a", "b", "x", "y"))
	second.Store("")
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/access_token":
			_, _ = fmt.Fprint(w, `{"access_token":"token","expires_in":3600}`)
		case "/r/golang/about":
			_, _ = fmt.Fprint(w, publicAbout)
		case "/r/golang/new":
			if after := r.URL.Query().Get("after"); after != "" {
				assert.Equal(t, "t3_c", after)
				assert.NotEmpty(t, second.Load())
				_, _ = fmt.Fprint(w, second.Load())
			} else {
				_, _ = fmt.Fprint(w, first.Load())
			}
		default:
			http.NotFound(w, r)
		}
	})
	ctx := t.Context()
	csv, err := Import(ctx, s.Store, ImportOptions{RootDir: "testdata/export"})
	require.NoError(t, err)
	result, err := s.Follow(ctx, "r/Golang")
	require.NoError(t, err)
	require.Len(t, result, 1)
	assert.Equal(t, 2, result[0].Added)
	result, err = s.Follow(ctx, "R/GOLANG")
	require.NoError(t, err)
	assert.Zero(t, result[0].Added)
	source, err := s.Store.GetSourceByTypeAndIdentifier(ctx, PublicSourceType, PublicIdentifier)
	require.NoError(t, err)
	assert.NotEqual(t, csv.SourceID, source.ID)
	ids, err := s.Store.MessageExistsBatchContext(ctx, source.ID, []string{"t3_a", "t3_b", "t3_x", "t3_y"})
	require.NoError(t, err)
	require.Len(t, ids, 2)
	post, err := s.Store.GetMessageContext(ctx, ids["t3_a"])
	require.NoError(t, err)
	assert.Equal(t, "reddit_post", post.MessageType)
	assert.Equal(t, "Post a", post.Subject)
	matched, _, err := s.Store.SearchMessageIDsQueryContext(ctx, &search.Query{TextTerms: []string{"subredditsync"}, MessageTypes: []string{"reddit_post"}}, 10)
	require.NoError(t, err)
	assert.Equal(t, []int64{ids["t3_b"]}, matched)
	assert.Equal(t, "r/golang", post.SourceConversationID)
	meta, err := s.Store.GetMessageMetadataContext(ctx, post.ID)
	require.NoError(t, err)
	assert.Contains(t, meta.String, "https://example.com/story")
	assert.NotContains(t, meta.String, "private_author")
	obj, err := s.Store.GetConversationMetadataContext(ctx, post.ConversationID)
	require.NoError(t, err)
	obj.String = `{"other":true,` + strings.TrimPrefix(obj.String, "{")
	require.NoError(t, s.Store.SetConversationMetadataContext(ctx, post.ConversationID, obj))
	// The newest known post disappeared, but an older one still proves overlap.
	first.Store(pageJSON("t3_b", "c", "b"))
	result, err = s.Sync(ctx, "r/golang")
	require.NoError(t, err)
	assert.Equal(t, 1, result[0].Added)
	assert.False(t, result[0].Gap)
	first.Store(emptyListing)
	_, err = s.Sync(ctx, "")
	require.NoError(t, err)
	// A looping cursor fails after a partial write. Keep the previous IDs.
	first.Store(pageJSON("t3_c", "d"))
	second.Store(pageJSON("t3_c", "e"))
	result, err = s.Sync(ctx, "")
	require.ErrorIs(t, err, ErrAllFailed)
	assert.Equal(t, 2, result[0].Added)
	subs, err := List(ctx, s.Store)
	require.NoError(t, err)
	require.Len(t, subs, 1)
	assert.Equal(t, []string{"t3_c", "t3_b"}, subs[0].Recent)
	assert.Contains(t, subs[0].LastError, "stalled")
	second.Store(pageJSON("", "e", "c"))
	result, err = s.Sync(ctx, "")
	require.NoError(t, err)
	assert.Zero(t, result[0].Added)
	assert.False(t, result[0].Gap)
	first.Store(pageJSON("", "f"))
	result, err = s.Sync(ctx, "")
	require.NoError(t, err)
	assert.True(t, result[0].Gap)
	result, err = s.Sync(ctx, "")
	require.NoError(t, err)
	assert.False(t, result[0].Gap)
	require.NoError(t, Remove(ctx, s.Store, "r/GoLang"))
	require.NoError(t, Remove(ctx, s.Store, "r/golang"))
	s.Config.ClientSecretEnv = ""
	result, err = s.Sync(ctx, "")
	require.NoError(t, err)
	assert.Empty(t, result)
	_, err = s.Store.GetMessageContext(ctx, post.ID)
	require.NoError(t, err)
	obj, err = s.Store.GetConversationMetadataContext(ctx, post.ConversationID)
	require.NoError(t, err)
	assert.Equal(t, sql.NullString{String: `{"other":true}`, Valid: true}, obj)
}
