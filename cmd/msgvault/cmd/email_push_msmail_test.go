package cmd

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/msmail"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/store"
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

func TestEmailPushMSMailRetiredDuringCheck(t *testing.T) {
	require := require.New(t)
	st, state, src, b := graphWakeFixture(t)
	run, err := st.StartSync(src.ID, src.SourceType)
	require.NoError(err)
	require.NoError(st.CompleteSyncAndPreserveSourceCursorContext(t.Context(), run, src.ID, `{"archive":"mailbox-state-v1:/delta"}`))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := st.RemoveSource(src.ID); err != nil {
			assert.NoError(t, err)
		}
		_, _ = fmt.Fprint(w, `{"value":[{"id":"receipt"}]}`)
	}))
	defer server.Close()
	changed, err := checkMSMail(t.Context(), b, st, state, func(context.Context, *invocation, *store.Source) (*msmail.Client, error) {
		return msmail.NewClient(server.URL, func(context.Context) (string, error) { return "tok", nil }, 1000), nil
	})
	require.False(changed)
	require.ErrorIs(err, errEmailPushBinding)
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
		wake := make(chan string, 1)
		s := scheduler.New(func(context.Context, string) error { assert.Fail(t, "unexpected cron pass"); return nil })
		s.WithAccountWakeSyncFunc(func(_ context.Context, id string) error { wake <- id; return nil })
		_, errs := s.AddAccountsFromConfig(cfg)
		require.Empty(errs)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		defer func() { <-s.Stop().Done() }()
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
				case 3:
					<-scan.Done()
					return false, scan.Err()
				default:
					return true, nil
				}
			})
		}()
		synctest.Sleep(5*time.Minute - time.Nanosecond)
		synctest.Wait()
		require.Equal(2, attempts)
		require.Empty(wake)
		synctest.Sleep(time.Nanosecond)
		synctest.Wait()
		require.Equal(3, attempts, "retry as soon as Graph permits it")
		require.Empty(wake)
		// The stalled scan expires after one minute, then the listener waits a minute.
		synctest.Sleep(2 * time.Minute)
		synctest.Wait()
		require.Len(wake, 1)
		require.Equal(b.identifier, <-wake)
		cancel()
		<-done
	})
}
