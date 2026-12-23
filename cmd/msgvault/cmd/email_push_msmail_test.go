package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/telemetry"
)

func graphWakeFixture(t *testing.T) (*store.Store, *invocation, *store.Source, emailPushBinding) {
	t.Helper()
	require := require.New(t)
	st, cfg, src := scheduledEmailPushFixture(t, sourceTypeMSMail, "graph@example.test")
	cfg.EmailPush.MSMailSourceIDs = []int64{src.ID}
	state := testInvocationWithConfig(cfg)
	state.logger = slog.New(slog.DiscardHandler)
	s := scheduler.New(func(context.Context, string) error { return nil })
	defer func() { <-s.Stop().Done() }()
	_, errs := s.AddAccountsFromConfig(cfg)
	require.Empty(errs)
	bindings, err := emailPushBindings(t.Context(), cfg, st, s, state.logger)
	require.NoError(err)
	require.Contains(bindings, src.Identifier)
	return st, state, src, bindings[src.Identifier]
}

func TestEmailPushMSMailArchivesWake(t *testing.T) {
	require := require.New(t)
	st, state, src, _ := graphWakeFixture(t)
	state.cfg.Microsoft.ClientID = "synthetic-client"
	mgr, err := newGraphMailManager(state, src)
	require.NoError(err)
	path := mgr.TokenPath(src.Identifier)
	require.NoError(os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(os.WriteFile(path, []byte(`{"access_token":"synthetic-token"}`), 0o600))

	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	http.DefaultTransport = testTransport(func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		switch r.URL.Path {
		case "/v1.0/me/mailFolders":
			_, _ = fmt.Fprint(w, `{"value":[{"id":"inbox","displayName":"Inbox"}]}`)
		case "/v1.0/me/mailFolders/inbox":
			_, _ = fmt.Fprint(w, `{"id":"inbox"}`)
		case "/v1.0/me/mailFolders/inbox/messages/delta":
			_, _ = fmt.Fprint(w, `{"value":[{"id":"receipt","receivedDateTime":"2024-01-01T10:00:00Z"}],"@odata.deltaLink":"/delta"}`)
		case "/v1.0/me/messages/receipt/$value":
			_, _ = fmt.Fprint(w, "From: sender@example.test\r\nTo: graph@example.test\r\nSubject: Receipt\r\nMessage-ID: <receipt@example.test>\r\n\r\nReceived\r\n")
		default:
			http.NotFound(w, r)
		}
		return w.Result(), nil
	})

	events := 0
	state.syncFailures = &telemetry.SyncFailures{Capture: func(string, map[string]any) error { events++; return nil }}
	failure := errors.New("synthetic outage")
	state.syncFailures.Record(t.Context(), src.SourceType, src.Identifier, failure)
	summary, err := runEmailPushSource(t.Context(), src, st, state, nil)
	require.NoError(err)
	require.NotNil(summary)
	require.Zero(summary.Errors)
	ids, err := st.MessageExistsBatchContext(t.Context(), src.ID, []string{"receipt"})
	require.NoError(err)
	require.Contains(ids, "receipt")
	state.syncFailures.Record(t.Context(), src.SourceType, src.Identifier, failure)
	require.Equal(2, events, "a successful wake clears the previous outage")
}

func TestEmailPushMSMailListener(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		cfg := config.NewDefaultConfig()
		cfg.HomeDir = t.TempDir()
		cfg.Accounts = []config.AccountSchedule{{Email: "graph@example.test", Schedule: "0 0 * * *", Enabled: true}}
		b := emailPushBinding{identifier: cfg.Accounts[0].Email, sourceType: sourceTypeMSMail, sourceID: 23}
		state := testInvocationWithConfig(cfg)
		state.logger = slog.New(slog.DiscardHandler)
		var wakes []string
		s := scheduler.New(func(context.Context, string) error { assert.Fail(t, "unexpected cron pass"); return nil })
		s.WithAccountWakeSyncFunc(func(_ context.Context, id string) error { wakes = append(wakes, id); return nil })
		_, errs := s.AddAccountsFromConfig(cfg)
		require.Empty(errs)
		ctx, cancel := context.WithCancel(t.Context())
		defer func() { <-s.Stop().Done() }()
		defer cancel()
		client := msgraph.NewClient("https://graph.example.test", func(context.Context) (string, error) { return "tok", nil }, 1000)
		previous := http.DefaultTransport
		defer func() { http.DefaultTransport = previous }()
		requests := 0
		http.DefaultTransport = testTransport(func(*http.Request) (*http.Response, error) {
			requests++
			if requests == 1 {
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{"Retry-After": {"180"}}, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		})
		attempts := 0
		done := make(chan struct{})
		go func() {
			defer close(done)
			runMSMailPushListener(ctx, b, s, state, func(scan context.Context) (bool, error) {
				attempts++
				switch attempts {
				case 1:
					return false, nil
				case 2:
					return false, &msgraph.ThrottledError{RetryAfter: 3 * time.Minute}
				default:
					_, err := client.GetRaw(scan, "/delta")
					return err == nil, err
				}
			})
		}()
		synctest.Sleep(5*time.Minute - time.Nanosecond)
		synctest.Wait()
		require.Equal(2, attempts)
		require.Empty(wakes)
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Equal(3, attempts, "retry as soon as Graph permits it")
		require.Empty(wakes)
		synctest.Sleep(3*time.Minute - time.Nanosecond)
		synctest.Wait()
		require.Equal(1, requests, "503 Retry-After must elapse before another request")
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Equal([]string{b.identifier}, wakes)
		cancel()
		<-done
	})
}
