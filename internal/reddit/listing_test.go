package reddit

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type fixtureTransport struct{ target *url.URL }

func (t fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Host = req.URL.Host
	r.URL.Scheme, r.URL.Host = t.target.Scheme, t.target.Host
	return http.DefaultTransport.RoundTrip(r)
}

func fixture(t *testing.T, handle http.HandlerFunc) Syncer {
	t.Helper()
	return fixtureWithStore(t, testutil.NewTestStore(t), handle)
}

func fixtureWithStore(t *testing.T, st *store.Store, handle http.HandlerFunc) Syncer {
	t.Helper()
	t.Setenv("TEST_REDDIT_SECRET", "fixture-secret")
	server := httptest.NewServer(handle)
	t.Cleanup(server.Close)
	target, err := url.Parse(server.URL)
	require.NoError(t, err)
	return Syncer{Store: st, Version: "test", transport: fixtureTransport{target},
		Config: config.RedditConfig{ClientID: "app", ClientSecretEnv: "TEST_REDDIT_SECRET", Contact: "operator@example.com"}}
}

func TestRedditAppGrantAndRenewal(t *testing.T) {
	var grants, reads atomic.Int32
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "msgvault/test (operator@example.com)", r.UserAgent())
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/access_token" {
			assert.Equal(t, "www.reddit.com", r.Host)
			assert.Equal(t, http.MethodPost, r.Method)
			id, secret, ok := r.BasicAuth()
			assert.True(t, ok)
			assert.Equal(t, "app", id)
			assert.Equal(t, "fixture-secret", secret)
			assert.Equal(t, "client_credentials", r.FormValue("grant_type"))
			expires := 3600
			if grants.Add(1) == 1 {
				expires = 1
			}
			_, _ = fmt.Fprintf(w, `{"access_token":"token%d","token_type":"bearer","expires_in":%d}`, grants.Load(), expires)
			return
		}
		assert.Equal(t, "oauth.reddit.com", r.Host)
		assert.Equal(t, fmt.Sprintf("Bearer token%d", grants.Load()), r.Header.Get("Authorization"))
		switch reads.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "0")
			http.Error(w, "provider secret", http.StatusTooManyRequests)
		case 2:
			assert.Equal(t, "/r/golang/about", r.URL.Path)
			_, _ = fmt.Fprint(w, publicAbout)
		default:
			assert.Equal(t, "/r/golang/new", r.URL.Path)
			assert.Equal(t, "100", r.URL.Query().Get("limit"))
			assert.Equal(t, "1", r.URL.Query().Get("raw_json"))
			_, _ = fmt.Fprint(w, emptyListing)
		}
	})
	results, err := s.Follow(t.Context(), "r/GoLang")
	require.NoError(t, err)
	require.Len(t, results, 1)
	assert.Equal(t, int32(2), grants.Load())
	assert.Equal(t, int32(3), reads.Load())
	assert.Zero(t, results[0].Added)
}

const publicAbout = `{"kind":"t5","data":{"display_name":"Golang","subreddit_type":"public"}}`
const emptyListing = `{"kind":"Listing","data":{"children":[],"after":null}}`

func TestRedditPreflight(t *testing.T) {
	var requests atomic.Int32
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) { requests.Add(1) })
	for _, name := range []string{"golang", "r/all", "R/Popular", "r/mod", "r/friends", "r/random", "r/u_user", "r/a+b", "r/test/new", "r/..", "r/test?x", "r/a b", "r/Kelvin"} {
		_, err := s.Follow(t.Context(), name)
		require.Error(t, err, name)
	}
	s.Config.ClientSecretEnv = ""
	_, err := s.Follow(t.Context(), "r/golang")
	require.ErrorContains(t, err, "client_secret_file")
	assert.Zero(t, requests.Load())
}

func TestRedditGrantCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
		cancel()
	})
	_, err := s.Follow(ctx, "r/golang")
	require.ErrorIs(t, err, context.Canceled)
}

func TestRedditPublicListingOnly(t *testing.T) {
	for _, tc := range []struct {
		name, about, page string
		status            int
	}{
		{"private", `{"kind":"t5","data":{"display_name":"golang","subreddit_type":"private"}}`, emptyListing, 200},
		{"mismatch", `{"kind":"t5","data":{"display_name":"other","subreddit_type":"public"}}`, emptyListing, 200},
		{"mixed", publicAbout, strings.Replace(pageJSON("", "a"), `"subreddit":"Golang"`, `"subreddit":"other"`, 1), 200},
		{"bad fullname", publicAbout, strings.Replace(pageJSON("", "a"), "t3_a", "t3_a?", 1), 200},
		{"missing children", publicAbout, `{"kind":"Listing","data":{}}`, 200},
		{"denied", publicAbout, "fixture-secret", 403},
		{"redirect", publicAbout, "fixture-secret", 302},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fixture(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/access_token":
					_, _ = fmt.Fprint(w, `{"access_token":"fixture-secret"}`)
				case "/r/golang/about":
					_, _ = fmt.Fprint(w, tc.about)
				case "/r/golang/new":
					assert.JSONEq(t, publicAbout, tc.about, "listing fetched before public subreddit verification")
					w.Header().Set("Location", "/unexpected")
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.page)
				default:
					assert.Fail(t, "unexpected redirect")
				}
			})
			results, err := s.Follow(t.Context(), "r/golang")
			require.ErrorIs(t, err, ErrAllFailed)
			require.Len(t, results, 1)
			require.Error(t, results[0].Err)
			assert.NotContains(t, results[0].Err.Error(), "fixture-secret")
			list, err := List(t.Context(), s.Store)
			require.NoError(t, err)
			assert.Empty(t, list)
		})
	}
}

type quotaTransport struct{ handle http.HandlerFunc }

func (q quotaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	w := httptest.NewRecorder()
	w.Header().Set("Content-Type", "application/json")
	if req.URL.Path == "/api/v1/access_token" {
		_, _ = fmt.Fprint(w, `{"access_token":"token"}`)
	} else if q.handle != nil {
		q.handle(w, req)
	} else {
		w.Header().Set("X-Ratelimit-Remaining", "0.0")
		w.Header().Set("X-Ratelimit-Reset", "60")
		_, _ = fmt.Fprint(w, publicAbout)
	}
	resp := w.Result()
	resp.Request = req
	return resp, nil
}

func TestRedditQuotaReset(t *testing.T) {
	t.Setenv("TEST_REDDIT_SECRET", "fixture-secret")
	synctest.Test(t, func(t *testing.T) {
		cfg := config.RedditConfig{ClientID: "app", ClientSecretEnv: "TEST_REDDIT_SECRET", Contact: "operator@example.com"}
		c, err := newClient(t.Context(), cfg, "test", quotaTransport{})
		require.NoError(t, err)
		require.NoError(t, c.public(t.Context(), "r/golang"))
		start := time.Now()
		assert.Equal(t, time.Minute, c.next.Sub(start))
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		time.AfterFunc(59*time.Second, cancel)
		_, err = c.page(ctx, "r/golang", "")
		require.ErrorIs(t, err, context.Canceled)
		assert.Equal(t, 59*time.Second, time.Since(start))
		require.NoError(t, c.public(t.Context(), "r/golang"))
		assert.Equal(t, time.Minute, time.Since(start))
	})
}

func TestRedditQuotaOnSuccessfulRetry(t *testing.T) {
	t.Setenv("TEST_REDDIT_SECRET", "fixture-secret")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		reads := 0
		transport := quotaTransport{handle: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/r/golang/about" {
				_, _ = fmt.Fprint(w, publicAbout)
				return
			}
			reads++
			switch reads {
			case 1:
				_, _ = fmt.Fprint(w, emptyListing)
			case 2:
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			case 3:
				assert.Equal(t, time.Second, time.Since(start))
				w.Header().Set("X-Ratelimit-Remaining", "0")
				w.Header().Set("X-Ratelimit-Reset", "60")
				_, _ = fmt.Fprint(w, pageJSON("t3_a", "a"))
			default:
				assert.Equal(t, "t3_a", r.URL.Query().Get("after"))
				assert.Equal(t, 61*time.Second, time.Since(start))
				_, _ = fmt.Fprint(w, emptyListing)
			}
		}}
		s := Syncer{Store: testutil.NewSQLiteTestStore(t), transport: transport,
			Config: config.RedditConfig{ClientID: "app", ClientSecretEnv: "TEST_REDDIT_SECRET", Contact: "operator@example.com"}}
		_, err := s.Follow(t.Context(), "r/golang")
		require.NoError(t, err)
		results, err := s.Sync(t.Context(), "r/golang")
		require.NoError(t, err, "%+v", results)
		require.Len(t, results, 1)
		assert.Equal(t, 1, results[0].Added)
		assert.Equal(t, 4, reads)
	})
}
