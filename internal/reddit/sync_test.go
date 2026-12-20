package reddit

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/jobctx"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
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

func listingFixture(t *testing.T, st *store.Store, first, second *atomic.Value, cursor string) Syncer {
	t.Helper()
	return fixtureWithStore(t, st, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/access_token":
			_, _ = fmt.Fprint(w, `{"access_token":"token","expires_in":3600}`)
		case "/r/golang/about":
			_, _ = fmt.Fprint(w, publicAbout)
		case "/r/golang/new":
			if after := r.URL.Query().Get("after"); after != "" {
				assert.Equal(t, cursor, after)
				assert.NotEmpty(t, second.Load())
				_, _ = fmt.Fprint(w, second.Load())
			} else {
				_, _ = fmt.Fprint(w, first.Load())
			}
		default:
			http.NotFound(w, r)
		}
	})
}

func TestRedditEmptyFollowThenTwoPages(t *testing.T) {
	var first, second atomic.Value
	first.Store(emptyListing)
	second.Store(pageJSON("", "d"))
	s := listingFixture(t, testutil.NewTestStore(t), &first, &second, "t3_c")
	ctx := t.Context()
	require.ErrorContains(t, Remove(ctx, s.Store, "r/golang"), "r/golang is not followed")
	_, err := s.Follow(ctx, "r/golang")
	require.NoError(t, err)
	first.Store(pageJSON("t3_c", "b", "c"))
	result, err := s.Sync(ctx, "")
	require.NoError(t, err)
	assert.Equal(t, 3, result[0].Added)
	assert.False(t, result[0].Gap)
	second.Store("")
	result, err = s.Sync(ctx, "")
	require.NoError(t, err)
	assert.Zero(t, result[0].Added)
}

func TestRedditNamedOperationsIsolateNewerState(t *testing.T) {
	var first, second atomic.Value
	first.Store(emptyListing)
	s := listingFixture(t, testutil.NewTestStore(t), &first, &second, "")
	ctx := t.Context()
	src, err := s.Store.GetOrCreateSourceContext(ctx, PublicSourceType, PublicIdentifier)
	require.NoError(t, err)
	id, err := s.Store.EnsureConversationWithTypeContext(ctx, src.ID, "r/example", "chat", "r/example")
	require.NoError(t, err)
	raw := sql.NullString{Valid: true, String: `{"reddit":{"name":"r/example","future":true}}`}
	require.NoError(t, s.Store.SetConversationMetadataContext(ctx, id, raw))
	_, err = s.Follow(ctx, "r/golang")
	require.NoError(t, err)
	_, err = s.Sync(ctx, "r/golang")
	require.NoError(t, err)
	require.NoError(t, Remove(ctx, s.Store, "r/golang"))
	_, err = s.Follow(ctx, "r/example")
	require.ErrorContains(t, err, "future")
	_, err = s.Sync(ctx, "r/example")
	require.ErrorContains(t, err, "future")
	require.ErrorContains(t, Remove(ctx, s.Store, "r/example"), "future")
	_, err = List(ctx, s.Store)
	require.ErrorContains(t, err, "future")
	got, err := s.Store.GetConversationMetadataContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, raw, got)
}

func TestRedditReplayRepairsStats(t *testing.T) {
	var first, second atomic.Value
	first.Store(emptyListing)
	s := listingFixture(t, testutil.NewSQLiteTestStore(t), &first, &second, "")
	ctx := t.Context()
	_, err := s.Follow(ctx, "r/golang")
	require.NoError(t, err)
	db := s.Store.DB()
	_, err = db.ExecContext(ctx, `CREATE TRIGGER fail_stats BEFORE UPDATE OF message_count ON conversations
	WHEN NEW.message_count = 1 BEGIN SELECT RAISE(ABORT, 'stats failed'); END`)
	require.NoError(t, err)
	first.Store(pageJSON("", "b"))
	result, err := s.Sync(ctx, "")
	require.ErrorIs(t, err, ErrAllFailed)
	require.Len(t, result, 1)
	require.ErrorContains(t, result[0].Err, "stats failed")
	assert.Equal(t, 1, result[0].Added)
	src, err := s.Store.GetSourceByTypeAndIdentifier(ctx, PublicSourceType, PublicIdentifier)
	require.NoError(t, err)
	failed, err := s.Store.GetLatestSyncContext(ctx, src.ID, 0)
	require.NoError(t, err)
	assert.EqualValues(t, 1, failed.MessagesAdded)
	_, err = db.ExecContext(ctx, "DROP TRIGGER fail_stats")
	require.NoError(t, err)
	result, err = s.Sync(ctx, "")
	require.NoError(t, err)
	assert.Zero(t, result[0].Added)
	var count int
	require.NoError(t, db.QueryRowContext(ctx, "SELECT message_count FROM conversations WHERE source_conversation_id = 'r/golang'").Scan(&count))
	assert.Equal(t, 1, count)
}

func TestRedditSubscriptionReplay(t *testing.T) {
	var first, second atomic.Value
	first.Store(pageJSON("t3_y", "a", "b", "x", "y"))
	second.Store("")
	s := listingFixture(t, testutil.NewTestStore(t), &first, &second, "t3_d")
	ctx := t.Context()
	account, err := s.Store.GetOrCreateSourceContext(ctx, "reddit", "owner")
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
	assert.NotEqual(t, account.ID, source.ID)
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
	first.Store(pageJSON("t3_d", "d"))
	second.Store(pageJSON("t3_d", "e"))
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
	require.ErrorContains(t, Remove(ctx, s.Store, "r/golang"), "r/golang is not followed")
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

func TestRedditPageBudgetAndPreemption(t *testing.T) {
	ctx := t.Context()
	yieldCtx, requestStop := jobctx.WithPreemption(ctx)
	var reads atomic.Int32
	var populated atomic.Bool
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/access_token":
			_, _ = fmt.Fprint(w, `{"access_token":"token","expires_in":3600}`)
		case "/r/golang/about":
			_, _ = fmt.Fprint(w, publicAbout)
		case "/r/example/about":
			_, _ = fmt.Fprint(w, strings.ReplaceAll(publicAbout, "Golang", "example"))
		case "/r/example/new":
			_, _ = fmt.Fprint(w, emptyListing)
		case "/r/golang/new":
			if !populated.Load() {
				_, _ = fmt.Fprint(w, emptyListing)
				return
			}
			n := reads.Add(1)
			if n == 1 {
				requestStop()
			}
			if n > maxListingPages+1 {
				http.Error(w, "over budget", http.StatusBadRequest)
				return
			}
			id := strconv.Itoa(int(n))
			if n == 2 {
				id = "1" // Replay the partially archived first page.
			}
			_, _ = fmt.Fprint(w, pageJSON("t3_"+id, id))
		default:
			http.NotFound(w, r)
		}
	})
	for _, name := range []string{"r/golang", "r/example"} {
		_, err := s.Follow(ctx, name)
		require.NoError(t, err)
	}
	before, err := List(ctx, s.Store)
	require.NoError(t, err)
	populated.Store(true)
	_, err = s.Sync(yieldCtx, "")
	require.NoError(t, err)
	assert.EqualValues(t, 1, reads.Load())
	after, err := List(ctx, s.Store)
	require.NoError(t, err)
	assert.Equal(t, before, after)

	results, err := s.Sync(ctx, "")
	require.NoError(t, err)
	require.Len(t, results, 2)
	assert.EqualValues(t, maxListingPages+1, reads.Load())
	assert.Equal(t, Result{Name: "r/golang", Added: maxListingPages - 1, Gap: true}, results[0])
	assert.Equal(t, Result{Name: "r/example"}, results[1])
	after, err = List(ctx, s.Store)
	require.NoError(t, err)
	assert.True(t, after[0].Gap)
	assert.Equal(t, []string{"t3_1"}, after[0].Recent)
}
