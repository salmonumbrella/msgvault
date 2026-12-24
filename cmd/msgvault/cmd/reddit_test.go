package cmd

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/reddit"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func redditFixture(t *testing.T) map[string]bool {
	t.Helper()
	t.Setenv("TEST_REDDIT_SECRET", "fixture")
	failures := map[string]bool{}
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = testTransport(func(req *http.Request) (*http.Response, error) {
		status := 200
		body := `{"access_token":"token","expires_in":3600}`
		if req.URL.Path != "/api/v1/access_token" {
			name := strings.Split(req.URL.Path, "/")[2]
			if failures[name] {
				status = 403
			}
			body = fmt.Sprintf(`{"kind":"Listing","data":{"children":[{"kind":"t3","data":{"id":"%[1]s","name":"t3_%[1]s","subreddit":"%[1]s","title":"Example","permalink":"/r/%[1]s/comments/%[1]s/example/","created_utc":1712345678}}]}}`, name)
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
	})
	return failures
}

func TestRedditCommands(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "reddit-secret"), []byte("fixture"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(`[reddit]
client_id = "app"
client_secret_file = "reddit-secret"
contact = "operator@example.com"
`), 0600))
	failures := redditFixture(t)
	run := func(args ...string) string {
		t.Helper()
		out, err := runRootForTest(t, home, append([]string{"source", "reddit"}, args...)...)
		require.NoError(t, err)
		return out
	}
	t.Run("list leaves an empty archive unchanged", func(t *testing.T) {
		st, err := store.OpenForTest(t.Context(), filepath.Join(home, "msgvault.db"))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, st.Close()) })
		require.NoError(t, st.InitSchemaContext(t.Context()))
		conn, err := st.DB().Conn(t.Context())
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()
		var before, after int
		require.NoError(t, conn.QueryRowContext(t.Context(), "PRAGMA data_version").Scan(&before))
		out, err := runRootForTest(t, home, "source", "reddit", "list")
		require.NoError(t, err)
		assert.Contains(t, out, "No subreddits followed.")
		require.NoError(t, conn.QueryRowContext(t.Context(), "PRAGMA data_version").Scan(&after))
		assert.Equal(t, before, after)
	})
	assert.Contains(t, run("add", "r/GoLang"), "1 new post")
	assert.Contains(t, run("list"), "r/golang")
	t.Run("failed add leaves the shared source healthy", func(t *testing.T) {
		failures["golnag"] = true
		out, err := runRootForTest(t, home, "source", "reddit", "add", "r/golnag")
		require.Error(t, err)
		assert.Contains(t, out, "r/golnag failed")
		st, err := store.OpenForTest(t.Context(), filepath.Join(home, "msgvault.db"))
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, st.Close()) })
		src, err := st.GetSourceByTypeAndIdentifier(t.Context(), reddit.PublicSourceType, reddit.PublicIdentifier)
		require.NoError(t, err)
		latest, err := st.GetLatestSyncContext(t.Context(), src.ID, 0)
		require.NoError(t, err)
		assert.Equal(t, store.SyncStatusCompleted, latest.Status)
		assert.EqualValues(t, 1, latest.ErrorsCount)
	})
	run("add", "r/example")
	failures["example"] = true
	assert.Contains(t, run("sync", "r/golang"), "r/golang")
	delete(failures, "example")
	failures["golang"] = true
	out, err := runRootForTest(t, home, "source", "reddit", "sync")
	require.ErrorContains(t, err, "1 of 2")
	assert.Contains(t, out, "r/golang failed")
	assert.Contains(t, out, "r/example: 0")
	out, err = runRootForTest(t, home, "source", "reddit", "remove", "r/golnag")
	require.ErrorContains(t, err, "r/golnag is not followed")
	assert.NotContains(t, out, "Stopped following")
	run("remove", "r/golang")
	assert.NotContains(t, run("list"), "r/golang")
}

func TestRedditMissingSchedule(t *testing.T) {
	var log strings.Builder
	logger := slog.New(slog.NewTextHandler(&log, nil))
	var cfg config.RedditConfig
	assert.False(t, shouldScheduleReddit(cfg, logger))
	assert.Empty(t, log.String())
	cfg.Enabled = true
	assert.False(t, shouldScheduleReddit(cfg, logger))
	assert.Contains(t, log.String(), "[reddit].schedule")
	cfg.Schedule = "@hourly"
	assert.True(t, shouldScheduleReddit(cfg, logger))
}

func TestRedditScheduledSync(t *testing.T) {
	failures := redditFixture(t)
	cfg := testConfigValue()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	cfg.Analytics.AutoBuildCache = false
	cfg.Reddit = config.RedditConfig{ClientID: "app", Contact: "operator@example.com", ClientSecretEnv: "TEST_REDDIT_SECRET"}
	ctx := testInvocationContext(t.Context(), cfg, invocationOptions{})
	st := testutil.NewTestStore(t)
	syncer := reddit.Syncer{Store: st, Config: cfg.Reddit, Version: "test"}
	for _, name := range []string{"r/golang", "r/example"} {
		_, err := syncer.Follow(ctx, name)
		require.NoError(t, err)
	}
	failures["golang"] = true
	require.NoError(t, runConfiguredRedditSync(ctx, st))
	failures["example"] = true
	require.ErrorIs(t, runConfiguredRedditSync(ctx, st), reddit.ErrAllFailed)
	job, ok := api.SchedulerJobNameForSource(reddit.PublicSourceType, reddit.PublicIdentifier)
	require.True(t, ok)
	assert.Equal(t, reddit.PublicSourceType, job)
	_, ok = api.SchedulerJobNameForSource("reddit", "owner")
	assert.False(t, ok)
}
