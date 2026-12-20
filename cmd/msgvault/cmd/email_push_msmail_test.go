package cmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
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
	"go.kenn.io/msgvault/internal/testutil"
)

func graphWakeFixture(t *testing.T) (*store.Store, *invocation, *store.Source, emailPushBinding) {
	t.Helper()
	require := require.New(t)
	st := testutil.NewTestStore(t)
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	src, err := st.GetOrCreateSource(sourceTypeMSMail, "graph@example.test")
	require.NoError(err)
	cfg.EmailPush = config.EmailPushConfig{MSMailSourceIDs: []int64{src.ID}}
	cfg.Accounts = []config.AccountSchedule{{Email: src.Identifier, Schedule: "0 0 * * *", Enabled: true}}
	state := testInvocationWithConfig(cfg)
	state.logger = slog.New(slog.DiscardHandler)
	s := scheduler.New(func(context.Context, string) error { return nil })
	defer func() { <-s.Stop().Done() }()
	_, errs := s.AddAccountsFromConfig(cfg)
	require.Empty(errs)
	bindings, err := prepareEmailPush(t.Context(), cfg, st, s, state)
	require.NoError(err)
	require.Contains(bindings, src.Identifier)
	return st, state, src, bindings[src.Identifier]
}

func TestEmailPushMSMailOwnership(t *testing.T) {
	for _, mode := range []string{"remove", "replace", "sync"} {
		t.Run(mode, func(t *testing.T) {
			require := require.New(t)
			st, state, src, b := graphWakeFixture(t)
			ctx := t.Context()
			factory := func(context.Context, *invocation, *store.Source) (*msmail.Client, error) {
				if mode == "sync" {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if strings.HasPrefix(r.URL.Path, "/me/mailFolders/") {
							http.NotFound(w, r)
							return
						}
						if r.URL.Path != "/me/mailFolders" {
							assert.Fail(t, "unexpected request", r.URL.Path)
						}
						_, _ = fmt.Fprint(w, `{"value":[]}`)
					}))
					t.Cleanup(server.Close)
					return msmail.NewClient(server.URL, func(context.Context) (string, error) { return "tok", nil }, 1000), nil
				}
				require.NoError(st.RemoveSource(src.ID))
				if mode == "replace" {
					other, err := st.GetOrCreateSource(src.SourceType, src.Identifier)
					require.NoError(err)
					if !st.IsPostgreSQL() {
						require.Equal(src.ID, other.ID)
					}
					_, token, err := st.BindEmailPushSource(ctx, other.ID)
					require.NoError(err)
					require.NotEqual(b.token, token)
				}
				return msmail.NewClient("https://example.test", func(context.Context) (string, error) {
					return "", errors.New("removed source must not reach Graph")
				}, 1000), nil
			}
			sum, err := scheduledMSMail(ctx, src, st, state, &b, factory)
			if mode == "sync" {
				require.NoError(err)
				require.Equal(src.ID, sum.SourceID)
				_, err = st.GetLastSuccessfulSync(src.ID)
				require.NoError(err)
			} else {
				require.ErrorIs(err, errEmailPushBinding)
				require.Nil(sum)
				var runs int
				require.NoError(st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM sync_runs").Scan(&runs))
				require.Zero(runs)
				if mode == "remove" {
					_, err = st.GetSourceByID(src.ID)
					require.ErrorIs(err, store.ErrSourceNotFound)
				}
			}
			if mode != "remove" && !st.IsPostgreSQL() {
				lock, err := st.AcquireSyncExecutionContext(ctx, src.ID)
				require.NoError(err)
				require.NoError(lock.Release())
			}
		})
	}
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

func failingGraphMailFactory(failure error) graphMailFactory {
	return func(context.Context, *invocation, *store.Source) (*msmail.Client, error) { return nil, failure }
}

func TestEmailPushMSMailSharedBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		st, state, src, b := graphWakeFixture(t)
		ctx := t.Context()
		stopped := errors.New("stop before network")
		unexpected := failingGraphMailFactory(errors.New("overlapping Graph clients"))
		// A scan in progress holds off both cron and wake imports.
		changed, err := checkMSMail(ctx, b, st, state, func(context.Context, *invocation, *store.Source) (*msmail.Client, error) {
			for _, binding := range []*emailPushBinding{nil, &b} {
				wait, cancel := context.WithCancel(ctx)
				done := make(chan error, 1)
				go func() {
					_, err := scheduledMSMail(wait, src, st, state, binding, unexpected)
					done <- err
				}()
				synctest.Wait()
				assert.Empty(t, done)
				cancel()
				assert.ErrorIs(t, <-done, context.Canceled)
			}
			return nil, stopped
		})
		require.ErrorIs(t, err, stopped)
		require.False(t, changed)

		// After the scan exits, each kind of import can enter. A check
		// arriving during either import skips immediately.
		for _, binding := range []*emailPushBinding{nil, &b} {
			_, err := scheduledMSMail(ctx, src, st, state, binding, func(context.Context, *invocation, *store.Source) (*msmail.Client, error) {
				changed, err := checkMSMail(ctx, b, st, state, unexpected)
				require.NoError(t, err)
				assert.False(t, changed)
				return nil, stopped
			})
			require.ErrorIs(t, err, stopped)
		}
	})
}

func TestEmailPushMSMailCronReplacementWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		require := require.New(t)
		ctx := t.Context()
		st := testutil.NewSQLiteTestStore(t)
		src, err := st.GetOrCreateSource(sourceTypeMSMail, "waiting@example.test")
		require.NoError(err)
		cfg := config.NewDefaultConfig()
		cfg.HomeDir = t.TempDir()
		cfg.Data.DataDir = cfg.HomeDir
		state := testInvocationWithConfig(cfg)
		gate := make(chan struct{}, 1)
		state.graphMailGates[src.ID] = gate
		gate <- struct{}{}
		stop := errors.New("client setup reached")
		factory := failingGraphMailFactory(stop)
		done := make(chan error, 1)
		go func() {
			_, err := scheduledMSMail(ctx, src, st, state, nil, factory)
			done <- err
		}()
		synctest.Wait()
		require.Empty(done)
		_, _, err = st.RemoveSourceSerialized(ctx, src.ID)
		require.NoError(err)
		replacement, err := st.GetOrCreateSource(src.SourceType, src.Identifier)
		require.NoError(err)
		require.Equal(src.ID, replacement.ID)
		<-gate
		require.ErrorIs(<-done, store.ErrSourceNotFound)
		_, err = scheduledMSMail(ctx, replacement, st, state, nil, factory)
		require.ErrorIs(err, stop, "a later cron pass can select the replacement")
	})
}

func TestEmailPushMSMailReplacementBeforeRun(t *testing.T) {
	require := require.New(t)
	st, _, src, b := graphWakeFixture(t)
	ctx := t.Context()
	execution, err := st.AcquireEmailPushExecution(ctx, src.ID, b.token)
	require.NoError(err)
	defer func() { require.NoError(execution.Release()) }()
	bound := &msmail.BoundImport{Execution: execution, Current: func(ctx context.Context, st *store.Store) (*store.Source, error) {
		old, err := b.current(ctx, st)
		require.NoError(err)
		_, _, err = st.RemoveSourceSerialized(ctx, src.ID)
		require.NoError(err)
		replacement, err := st.GetOrCreateSource(src.SourceType, src.Identifier)
		require.NoError(err)
		if !st.IsPostgreSQL() {
			require.Equal(src.ID, replacement.ID)
		}
		_, token, err := st.BindEmailPushSource(ctx, replacement.ID)
		require.NoError(err)
		require.NotEqual(b.token, token)
		return old, nil
	}}
	_, err = msmail.Import(ctx, st, nil, msmail.Options{Email: src.Identifier, Bound: bound}, slog.New(slog.DiscardHandler))
	require.ErrorIs(err, store.ErrSourceNotFound)
	var count int
	require.NoError(st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM sync_runs").Scan(&count))
	require.Zero(count)
}
