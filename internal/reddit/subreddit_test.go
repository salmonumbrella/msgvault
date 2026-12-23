package reddit

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
)

func testSubredditClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "server:msgvault:test (by example@example.com)", r.UserAgent())
		if r.URL.Path == "/token" {
			id, secret, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "example-reddit-app", id)
			assert.Equal(t, "example-reddit-secret", secret)
			assert.NoError(t, r.ParseForm())
			assert.Equal(t, "client_credentials", r.Form.Get("grant_type"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"access_token":"example-access-token","token_type":"bearer","expires_in":3600}`)
			return
		}
		assert.Equal(t, "Bearer example-access-token", r.Header.Get("Authorization"))
		assert.Equal(t, "100", r.URL.Query().Get("limit"))
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client := NewClient("example-reddit-app", "example-reddit-secret", "server:msgvault:test (by example@example.com)")
	client.TokenURL = server.URL + "/token"
	client.APIBase = server.URL
	return client
}
func servePosts(w http.ResponseWriter, after string, posts ...subredditPost) {
	page := listing{Kind: "Listing"}
	page.Data.After = after
	for _, post := range posts {
		page.Data.Children = append(page.Data.Children, struct {
			Kind string        `json:"kind"`
			Data subredditPost `json:"data"`
		}{Kind: "t3", Data: post})
	}
	raw, _ := json.Marshal(page)
	_, _ = w.Write(raw)
}
func examplePost(id string) subredditPost {
	return subredditPost{Name: "t3_" + id, Subreddit: "examplesub", Title: "Example post", Selftext: "Fictional **post**", Created: 1800000000, Permalink: "/r/examplesub/comments/" + id, URL: "https://example.com/post"}
}
func TestSubredditNames(t *testing.T) {
	for raw, want := range map[string]string{"r/golang": "r/golang", "/r/GoLang": "r/golang", "examplesub": "r/examplesub"} {
		got, err := NormalizeSubreddit(raw)
		require.NoError(t, err)
		assert.Equal(t, want, got)
	}
	for _, raw := range []string{"r/all", "r/u_x", "r/a", "r/bad-name", "r/random", "r/friends"} {
		_, err := NormalizeSubreddit(raw)
		require.Error(t, err)
	}
}
func TestSubredditFollowAndResume(t *testing.T) {
	st := testutil.NewTestStore(t)
	removed := examplePost("removed")
	removed.Selftext = "[removed]"
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) { servePosts(w, "", examplePost("first"), removed) })
	syncer := NewSubredditSyncer(st, client)
	summary, err := syncer.Follow(t.Context(), []string{"r/examplesub"})
	require.NoError(t, err)
	require.Len(t, summary.Subreddits, 1)
	require.NoError(t, summary.Subreddits[0].Err)
	assert.Equal(t, 1, summary.Added())
	assert.Equal(t, 1, summary.Subreddits[0].Skipped)
	_, err = st.DB().ExecContext(t.Context(), "UPDATE conversations SET message_count = 99")
	require.NoError(t, err)
	summary, err = syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	assert.Zero(t, summary.Added())
	var count int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT message_count FROM conversations").Scan(&count))
	assert.Equal(t, 1, count)
	registry := NewSubredditRegistry(st)
	states, err := registry.List(t.Context())
	require.NoError(t, err)
	require.Len(t, states, 1)
	assert.Equal(t, []string{"t3_first", "t3_removed"}, states[0].Recent)
	source, err := registry.Source(t.Context())
	require.NoError(t, err)
	id, err := st.EnsureConversationWithTypeContext(t.Context(), source.ID, "r/examplesub", "channel", "r/examplesub")
	require.NoError(t, err)
	require.NoError(t, st.UpdateConversationMetadataKeyContext(t.Context(), id, "unrelated", func(current jsontext.Value) (jsontext.Value, error) { return []byte(`"keep"`), nil }))
	_, err = registry.Remove(t.Context(), "examplesub")
	require.NoError(t, err)
	states, err = registry.List(t.Context())
	require.NoError(t, err)
	assert.False(t, states[0].Followed())
	_, err = registry.Add(t.Context(), "examplesub")
	require.NoError(t, err)
	metadata, err := st.GetConversationMetadataContext(t.Context(), id)
	require.NoError(t, err)
	assert.Contains(t, metadata.String, `"unrelated":"keep"`)
	exists, err := st.MessageExistsBatchContext(t.Context(), source.ID, []string{"t3_first"})
	require.NoError(t, err)
	assert.Len(t, exists, 1)
	var body string
	require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind(
		"SELECT mb.body_text FROM messages m JOIN message_bodies mb ON mb.message_id = m.id WHERE m.source_message_id = ?"), "t3_first").Scan(&body))
	assert.Contains(t, body, "https://example.com/post")
	message := examplePost("first").message("r/examplesub")
	assert.Equal(t, "Fictional **post**\n\nhttps://example.com/post", message.BodyMarkdown)
	assert.Equal(t, "Example post", message.Title)
	assert.Equal(t, "https://www.reddit.com/r/examplesub/comments/first", message.URL)
	assert.Equal(t, map[string]any{"outbound_url": "https://example.com/post"}, message.Metadata)
	assert.Equal(t, "r/examplesub", message.Sender.ID)
	assert.Empty(t, message.Sender.Email)
}
func TestSubredditPagingFailureAndOverlap(t *testing.T) {
	st := testutil.NewTestStore(t)
	var mode atomic.Value
	mode.Store("first")
	var requests atomic.Int32
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if mode.Load() == "first" {
			servePosts(w, "", examplePost("old"), examplePost("older"))
			return
		}
		if r.URL.Query().Get("after") == "" {
			servePosts(w, "t3_next", examplePost("new"))
			return
		}
		if mode.Load() == "fail" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		servePosts(w, "t3_unused", examplePost("middle"), examplePost("older"))
	})
	syncer := NewSubredditSyncer(st, client)
	registry := NewSubredditRegistry(st)
	_, err := syncer.Follow(t.Context(), []string{"examplesub"})
	require.NoError(t, err)
	mode.Store("fail")
	summary, err := syncer.Sync(t.Context(), nil)
	require.Error(t, err)
	assert.Equal(t, 1, summary.Added())
	states, err := registry.List(t.Context())
	require.NoError(t, err)
	assert.NotEmpty(t, states[0].LastError)
	assert.Equal(t, []string{"t3_old", "t3_older"}, states[0].Recent)
	mode.Store("recover")
	requests.Store(0)
	summary, err = syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Added())
	assert.Equal(t, int32(2), requests.Load())
	states, err = registry.List(t.Context())
	require.NoError(t, err)
	assert.Empty(t, states[0].LastError)
	assert.Equal(t, []string{"t3_new"}, states[0].Recent)
}
func TestSubredditEmptyListingKeepsOverlap(t *testing.T) {
	st := testutil.NewTestStore(t)
	var mode atomic.Value
	mode.Store("first")
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case mode.Load() == "first":
			servePosts(w, "", examplePost("old"))
		case mode.Load() == "empty":
			servePosts(w, "")
		case r.URL.Query().Get("after") == "":
			servePosts(w, "t3_next", examplePost("new"))
		default:
			servePosts(w, "", examplePost("middle"), examplePost("old"))
		}
	})
	syncer := NewSubredditSyncer(st, client)
	registry := NewSubredditRegistry(st)
	_, err := syncer.Follow(t.Context(), []string{"examplesub"})
	require.NoError(t, err)
	mode.Store("empty")
	_, err = syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	states, err := registry.List(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"t3_old"}, states[0].Recent)
	mode.Store("posted")
	summary, err := syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, 2, summary.Added())
	assert.False(t, summary.Subreddits[0].Truncated)
}
func TestSubredditBudget(t *testing.T) {
	st := testutil.NewTestStore(t)
	var first atomic.Bool
	first.Store(true)
	var requests atomic.Int32
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		if first.Load() {
			servePosts(w, "", examplePost("old"))
			return
		}
		n := requests.Add(1)
		servePosts(w, "t3_next", examplePost(fmt.Sprintf("new%d", n)))
	})
	syncer := NewSubredditSyncer(st, client)
	_, err := syncer.Follow(t.Context(), []string{"examplesub"})
	require.NoError(t, err)
	first.Store(false)
	summary, err := syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	assert.Equal(t, int32(maxPages), requests.Load())
	assert.True(t, summary.Subreddits[0].Truncated)
}
func TestSubredditPrivateAndRetry(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusFound} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			st := testutil.NewTestStore(t)
			client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Location", "https://example.test")
				w.WriteHeader(status)
			})
			summary, err := NewSubredditSyncer(st, client).Follow(t.Context(), []string{"examplesub"})
			require.NoError(t, err)
			require.ErrorContains(t, summary.Subreddits[0].Err, "private, banned or does not exist")
			states, err := NewSubredditRegistry(st).List(t.Context())
			require.NoError(t, err)
			assert.Empty(t, states)
		})
	}
	var attempts atomic.Int32
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		if attempts.Add(1) == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		servePosts(w, "", examplePost("ok"))
	})
	_, err := client.page(t.Context(), "r/examplesub", "")
	require.NoError(t, err)
	assert.Equal(t, int32(2), attempts.Load())
}
func TestSubredditCancellationAndTokenError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, "private response text")
	}))
	t.Cleanup(server.Close)
	client := NewClient("example-reddit-app", "example-reddit-secret", "example")
	client.TokenURL = server.URL
	_, err := client.page(t.Context(), "r/examplesub", "")
	require.ErrorContains(t, err, "app credentials refused by Reddit (HTTP 401)")
	assert.NotContains(t, err.Error(), "private response")
	st := testutil.NewTestStore(t)
	var cancelFetch atomic.Bool
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client = testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		if cancelFetch.Load() {
			cancel()
			<-r.Context().Done()
			return
		}
		servePosts(w, "", examplePost("old"))
	})
	syncer := NewSubredditSyncer(st, client)
	_, err = syncer.Follow(ctx, []string{"examplesub"})
	require.NoError(t, err)
	before, err := NewSubredditRegistry(st).List(ctx)
	require.NoError(t, err)
	cancelFetch.Store(true)
	_, err = syncer.Sync(ctx, nil)
	require.ErrorIs(t, err, context.Canceled)
	after, err := NewSubredditRegistry(st).List(t.Context())
	require.NoError(t, err)
	assert.Equal(t, before, after)
}
func TestSubredditTokenOutage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(server.Close)
	client := NewClient("example-reddit-app", "example-reddit-secret", "example")
	client.TokenURL = server.URL
	_, err := client.page(t.Context(), "r/examplesub", "")
	require.ErrorContains(t, err, "503")
	assert.NotContains(t, err.Error(), "credentials refused")
}
func TestSubredditRemovedDuringFetch(t *testing.T) {
	st := testutil.NewTestStore(t)
	registry := NewSubredditRegistry(st)
	var remove atomic.Bool
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		if remove.Load() {
			_, err := registry.Remove(t.Context(), "examplesub")
			assert.NoError(t, err)
		}
		servePosts(w, "", examplePost("old"))
	})
	syncer := NewSubredditSyncer(st, client)
	_, err := syncer.Follow(t.Context(), []string{"examplesub"})
	require.NoError(t, err)
	remove.Store(true)
	_, err = syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	states, err := registry.List(t.Context())
	require.NoError(t, err)
	assert.False(t, states[0].Followed())
}

func TestSubredditMalformedListing(t *testing.T) {
	for _, body := range []string{
		`{"kind":"Other","data":{}}`,
		`{"kind":"Listing","data":{"children":[{"kind":"t3","data":{"name":"bad","subreddit":"examplesub"}}]}}`,
		`{"kind":"Listing","data":{"children":[{"kind":"t3","data":{"name":"t3_ok","subreddit":"othersub"}}]}}`,
	} {
		client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) { _, _ = fmt.Fprint(w, body) })
		_, err := client.page(t.Context(), "r/examplesub", "")
		require.Error(t, err)
	}
}
func TestSubredditEmptyFirstScan(t *testing.T) {
	st := testutil.NewTestStore(t)
	var posted atomic.Bool
	var requests atomic.Int32
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if posted.Load() {
			servePosts(w, "t3_next", examplePost("new"))
			return
		}
		servePosts(w, "")
	})
	syncer := NewSubredditSyncer(st, client)
	summary, err := syncer.Follow(t.Context(), []string{"examplesub"})
	require.NoError(t, err)
	require.NoError(t, summary.Subreddits[0].Err)
	states, err := NewSubredditRegistry(st).List(t.Context())
	require.NoError(t, err)
	require.Len(t, states, 1)
	assert.NotNil(t, states[0].CheckedAt)
	assert.Empty(t, states[0].Recent)

	// A checked follow with no earlier posts still scans only the newest page.
	posted.Store(true)
	requests.Store(0)
	summary, err = syncer.Sync(t.Context(), nil)
	require.NoError(t, err)
	require.NoError(t, summary.Subreddits[0].Err)
	assert.Equal(t, int32(1), requests.Load())
	assert.Equal(t, 1, summary.Added())
	assert.False(t, summary.Subreddits[0].Truncated)
}
func TestSubredditInvalidPostSkipped(t *testing.T) {
	st := testutil.NewTestStore(t)
	invalid := examplePost("invalid")
	invalid.Selftext = "Fictional \x00 post"
	client := testSubredditClient(t, func(w http.ResponseWriter, r *http.Request) { servePosts(w, "", invalid, examplePost("good")) })
	summary, err := NewSubredditSyncer(st, client).Follow(t.Context(), []string{"examplesub"})
	require.NoError(t, err)
	require.Len(t, summary.Subreddits, 1)
	require.NoError(t, summary.Subreddits[0].Err)
	assert.Equal(t, 1, summary.Subreddits[0].Added)
	assert.Equal(t, 1, summary.Subreddits[0].Skipped)
}
func TestSubredditSelfPostBody(t *testing.T) {
	post := examplePost("self")
	post.IsSelf = true
	assert.Equal(t, "Fictional **post**", post.message("r/examplesub").BodyMarkdown)
}
