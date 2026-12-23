package cmd

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/beeper"
	"go.kenn.io/msgvault/internal/clirun"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/telemetry"
	"go.kenn.io/msgvault/internal/testutil"
	"golang.org/x/time/rate"
)

func TestManualSyncBeeperRefreshesChatStateWithoutMessages(t *testing.T) {
	resetSyncBeeperRoutingGlobals(t)
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	cfg, st, _, _ := beeperStateFixture(t, false)
	require.NoError(t, st.Close())
	cmd := newSyncBeeperCmd()
	cmd.SetContext(withInvocation(t.Context(), testInvocationWithConfig(cfg)))
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	require.NoError(t, cmd.Execute(), output.String())
	var err error
	st, err = store.Open(cfg.DatabaseDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	for chat, want := range map[string]int{"archived": 1, "unread": 1, "excluded": 0} {
		var count int
		require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM provider_conversation_observations o JOIN conversations c ON c.id=o.conversation_id WHERE c.source_conversation_id=?`, chat).Scan(&count))
		assert.Equal(t, want, count, chat)
	}
}

func TestManualSyncBeeperIndependentAccountState(t *testing.T) {
	resetSyncBeeperRoutingGlobals(t)
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	cfg, st, _, _ := beeperStateFixture(t, true)
	src, err := st.GetOrCreateSource(sourceTypeBeeper, "broken")
	require.NoError(t, err)
	_, err = st.EnsureConversation(t.Context(), src.ID, "broken-chat", "Broken")
	require.NoError(t, err)
	require.NoError(t, st.Close())
	cmd := newSyncBeeperCmd()
	cmd.SetContext(withInvocation(t.Context(), testInvocationWithConfig(cfg)))
	cmd.SetArgs([]string{"--account", "broken", "--account", "ready"})
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	require.ErrorContains(t, cmd.Execute(), "beeper conversation state")
	st, err = store.Open(cfg.DatabaseDSN())
	require.NoError(t, err)
	t.Cleanup(func() { _ = st.Close() })
	var count int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM provider_conversation_observations WHERE unread_count=2").Scan(&count))
	assert.Equal(t, 1, count)
}

func TestScheduledBeeperAccountsKeepIndependentFailuresAcrossPartialPass(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	state := testInvocationWithConfig(lifecycleTestConfig(t.TempDir()))
	events := 0
	state.syncFailures = &telemetry.SyncFailures{Capture: func(event string, props map[string]any) error {
		assert.Equal("sync_failed", event)
		assert.Equal("beeper", props["sync_source"])
		events++
		return nil
	}}
	ctx := withInvocation(t.Context(), state)
	rotation := &scheduledAccountRotation{}
	accounts := []string{"signal", "telegram"}
	rebuild := func() error { return nil }
	fail := func(string) (bool, error) { return false, errors.New("synthetic outage") }
	require.Error(runScheduledAccountAttempts(ctx, sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil, fail, rebuild))
	assert.Equal(2, events, "each account starts its own outage")
	var visited []string
	require.NoError(runScheduledAccountAttempts(ctx, sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil, func(account string) (bool, error) {
		visited = append(visited, account)
		return true, nil // Budget exhausted before completing this account.
	}, rebuild))
	assert.Equal([]string{"signal"}, visited)
	require.Error(runScheduledAccountAttempts(ctx, sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil, fail, rebuild))
	assert.Equal(2, events, "a budget stop leaves both outages unresolved")
	require.NoError(runScheduledAccountAttempts(ctx, sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil,
		func(string) (bool, error) { return false, nil }, rebuild))
	require.Error(runScheduledAccountAttempts(ctx, sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil,
		func(string) (bool, error) { return true, errors.New("synthetic outage") }, rebuild))
	assert.Equal(3, events, "a stopped attempt still records a real error after recovery")
}

func TestBeeperMissingTokenRecordsResolvedAccountFailures(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.Beeper.ExcludeAccounts = []string{"excluded-example"}
	for _, accountID := range []string{"signal-example", "telegram-example", "excluded-example", "historical-example", "marked-example"} {
		source, err := st.GetOrCreateSource(sourceTypeBeeper, accountID)
		require.NoError(err)
		if accountID == "historical-example" {
			historyOnly := true
			_, err = st.UpdateSourceSettingsContext(t.Context(), source.ID, store.SourceSettingsUpdate{HistoryOnly: &historyOnly})
			require.NoError(err)
		}
		if accountID == "marked-example" {
			require.NoError(st.SetArchiveMarker(t.Context(), store.BeeperReanchorMarkerKey(source.ID), "synthetic verification required"))
		}
	}
	state := testInvocationWithConfig(cfg)
	events := 0
	state.syncFailures = &telemetry.SyncFailures{Capture: func(event string, props map[string]any) error {
		assert.Equal("sync_failed", event)
		assert.Equal(map[string]any{"sync_source": "beeper", "reason": "other"}, props)
		events++
		return nil
	}}
	ctx := withInvocation(t.Context(), state)
	err := runConfiguredBeeperSync(ctx, st)
	require.EqualError(err, "no Beeper Desktop token found (run 'add-beeper' first)")
	assert.Equal(2, events, "each resolved account records a failure")
}

func TestResolveBeeperSyncAccountsValidatesAndDeduplicatesExplicitIDs(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := testutil.NewTestStore(t)

	_, err := st.GetOrCreateSource(sourceTypeBeeper, "signal")
	require.NoError(err)
	_, err = st.GetOrCreateSource(sourceTypeBeeper, "telegram")
	require.NoError(err)

	accounts, err := resolveBeeperSyncAccounts(t.Context(), st, []string{"signal", "signal", "telegram"}, testConfigValue())
	require.NoError(err)
	assert.Equal([]string{"signal", "telegram"}, accounts)

	_, err = resolveBeeperSyncAccounts(t.Context(), st, []string{"signal", "typo"}, testConfigValue())
	require.ErrorContains(err, `beeper account "typo" is not registered`)
}

func TestResolveBeeperSyncAccountsMatchesAliasCaseInsensitively(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource(sourceTypeBeeper, "signal")
	require.NoError(err)
	alias := "Work Chat"
	_, err = st.UpdateSourceSettingsContext(t.Context(), source.ID, store.SourceSettingsUpdate{Alias: &alias})
	require.NoError(err)

	accounts, err := resolveBeeperSyncAccounts(t.Context(), st, []string{"work chat"}, testConfigValue())
	require.NoError(err)
	assert.Equal([]string{"signal"}, accounts)
}

func TestOpenBeeperImporterExplainsFilteredAccountsWithoutBlamingHistoryOnly(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.Beeper.ExcludeAccounts = []string{"signal"}
	require.NoError(beeper.SaveToken(cfg.TokensDir(), "synthetic-token"))

	st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
	_, err := st.GetOrCreateSource(sourceTypeBeeper, "signal")
	require.NoError(err)
	require.NoError(st.Close())

	importer, _, accountIDs, dbPath, cleanup, err := openBeeperImporter(t.Context(), nil, testInvocationWithConfig(cfg), false)
	if cleanup != nil {
		cleanup()
	}
	require.ErrorContains(err, "no active Beeper accounts to sync")
	assert.Nil(importer)
	assert.Empty(accountIDs)
	assert.Empty(dbPath)
	assert.NotContains(err.Error(), "history-only")
}

func TestFilterBeeperReanchorMarkedAccounts(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := testutil.NewTestStore(t)

	blocked, err := st.GetOrCreateSource(sourceTypeBeeper, "blocked")
	require.NoError(err)
	_, err = st.GetOrCreateSource(sourceTypeBeeper, "ready")
	require.NoError(err)
	require.NoError(st.SetArchiveMarker(t.Context(), store.BeeperReanchorMarkerKey(blocked.ID),
		"manual verification required"))

	previousLogger := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	eligible, err := filterBeeperAccounts(t.Context(), st, []string{"blocked", "ready"}, true)
	require.NoError(err)
	require.Len(eligible, 1)
	assert.Equal("ready", eligible[0].Identifier)
	assert.Contains(logs.String(), "skipping scheduled Beeper sync until manual anchor verification")
	assert.Contains(logs.String(), "account=blocked")
	assert.Contains(logs.String(), fmt.Sprintf("source_id=%d", blocked.ID))
	assert.Contains(logs.String(), "msgvault sync-beeper reanchor --account blocked")
	assert.Contains(logs.String(), fmt.Sprintf("msgvault update-account --source-id %d --history-only", blocked.ID))
}

func TestFilterBeeperStateAccountsKeepsResolvableAccounts(t *testing.T) {
	st := testutil.NewTestStore(t)
	blocked, err := st.GetOrCreateSource(sourceTypeBeeper, "blocked")
	require.NoError(t, err)
	_, err = st.GetOrCreateSource(sourceTypeBeeper, "ready")
	require.NoError(t, err)
	require.NoError(t, st.SetArchiveMarker(t.Context(), store.BeeperReanchorMarkerKey(blocked.ID), "verification required"))
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	eligible, err := filterBeeperStateAccounts(t.Context(), st, []string{"missing", "blocked", "ready"})
	require.Error(t, err)
	require.Len(t, eligible, 1)
	assert.Equal(t, "ready", eligible[0].Identifier)
	assert.Contains(t, logs.String(), "skipping Beeper conversation state refresh")
	assert.NotContains(t, logs.String(), "scheduled")
}

func TestScheduledBeeperAttemptsRebuildAfterPartialFailure(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)

	var attempted []string
	rebuilds := 0
	err := runScheduledAccountAttempts(
		t.Context(), sourceTypeBeeper, cooperativeAccountPreemption,
		[]string{"signal", "telegram"},
		&scheduledAccountRotation{},
		nil,
		func(accountID string) (bool, error) {
			attempted = append(attempted, accountID)
			if accountID == "signal" {
				return false, errors.New("partial sync")
			}
			return false, nil
		},
		func() error {
			rebuilds++
			return nil
		},
	)

	require.ErrorContains(err, "beeper signal: partial sync")
	assert.Equal([]string{"signal", "telegram"}, attempted, "one failure must not starve later accounts")
	assert.Equal(1, rebuilds, "any attempted import may write messages and must trigger a cache rebuild")
}

func TestScheduledBeeperAttemptsReturnsRefreshError(t *testing.T) {
	importErr := errors.New("partial sync")
	refreshErr := errors.New("refresh failed")

	err := runScheduledAccountAttempts(
		t.Context(), sourceTypeBeeper, cooperativeAccountPreemption,
		[]string{"signal"},
		&scheduledAccountRotation{},
		nil,
		func(string) (bool, error) { return false, importErr },
		func() error { return refreshErr },
	)

	require.ErrorIs(t, err, importErr)
	require.ErrorIs(t, err, refreshErr)
}

func TestScheduledBeeperAttemptsRotatesAfterStop(t *testing.T) {
	assert := assert.New(t)
	rotation := &scheduledAccountRotation{}
	accounts := []string{"a", "b", "c"}
	noRebuild := func() error { return nil }

	var first []string
	require.NoError(t, runScheduledAccountAttempts(t.Context(), sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil,
		func(id string) (bool, error) {
			first = append(first, id)
			return id == "b", nil
		}, noRebuild))
	assert.Equal([]string{"a", "b"}, first, "a stopped account ends the job")

	var second []string
	require.NoError(t, runScheduledAccountAttempts(t.Context(), sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil,
		func(id string) (bool, error) {
			second = append(second, id)
			return false, nil
		}, noRebuild))
	assert.Equal([]string{"c", "a", "b"}, second, "the next run reaches accounts after the stopped account")

	var third []string
	require.NoError(t, runScheduledAccountAttempts(t.Context(), sourceTypeBeeper, cooperativeAccountPreemption, accounts, rotation, nil,
		func(id string) (bool, error) {
			third = append(third, id)
			return false, nil
		}, noRebuild))
	assert.Equal([]string{"a", "b", "c"}, third, "a complete run restarts from the first account")
}

func TestScheduledBeeperAttemptsStopBetweenAccounts(t *testing.T) {
	assert := assert.New(t)
	rotation := &scheduledAccountRotation{}
	var attempted []string
	stopped := false
	require.NoError(t, runScheduledAccountAttempts(t.Context(), sourceTypeBeeper, cooperativeAccountPreemption, []string{"a", "b", "c"}, rotation,
		func() bool { return stopped },
		func(id string) (bool, error) {
			attempted = append(attempted, id)
			stopped = true // budget spent by the first account
			return false, nil
		}, func() error { return nil }))
	assert.Equal([]string{"a"}, attempted)
	assert.Equal([]string{"b", "c", "a"}, rotation.order([]string{"a", "b", "c"}),
		"the next run starts with the first account not reached")
}

func TestScheduledBeeperAttemptsResumeAtAccountInterruptedByYield(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	rotation := &scheduledAccountRotation{}
	ctx, cancel := context.WithCancel(t.Context())
	var attempted []string
	err := runScheduledAccountAttempts(ctx, sourceTypeBeeper, cooperativeAccountPreemption, []string{"a", "b", "c"}, rotation, nil,
		func(id string) (bool, error) {
			attempted = append(attempted, id)
			if id == "b" {
				cancel() // an API request made the scheduled job yield mid-account
				return false, context.Canceled
			}
			return false, nil
		}, func() error { return nil })
	require.ErrorIs(err, context.Canceled)
	assert.Equal([]string{"a", "b"}, attempted)
	assert.Equal([]string{"c", "a", "b"}, rotation.order([]string{"a", "b", "c"}),
		"the next run reaches accounts after the interrupted account")
}

func TestPrintBeeperSummaryReportsIdentityReplayPending(t *testing.T) {
	assert := assert.New(t)
	cmd := newSyncBeeperCmd()
	var stdout bytes.Buffer
	cmd.SetOut(&stdout)

	printBeeperSummary(cmd.OutOrStdout(), "telegram", &beeper.ImportSummary{
		IdentityReplayErrors: 1,
		Errors:               1,
	})

	assert.Contains(stdout.String(), "1 identity replay pending")
	assert.Contains(stdout.String(), "1 errors")
}

func resetSyncBeeperRoutingGlobals(t *testing.T) {
	t.Helper()
	oldLimit := syncBeeperLimit
	oldFull := syncBeeperFull
	oldNoMedia := syncBeeperNoMedia
	oldAccounts := syncBeeperAccounts
	t.Cleanup(func() {
		syncBeeperLimit = oldLimit
		syncBeeperFull = oldFull
		syncBeeperNoMedia = oldNoMedia
		syncBeeperAccounts = oldAccounts
	})
	syncBeeperLimit = 0
	syncBeeperFull = false
	syncBeeperAccounts = nil
}

func TestSyncBeeperCommandUsesDaemonRunner(t *testing.T) {
	assert := assert.New(t)

	resetSyncBeeperRoutingGlobals(t)

	server, requests := newDaemonCLIRunnerTestServer(t, func(req daemonCLIRunTestRequest) {
		assert.Equal([]string{
			"sync-beeper",
			"--account=signal",
			"--account=telegram",
			"--full",
			"--limit=25",
		}, req.Args, "args")
	}, `{"type":"stdout","data":"Syncing Beeper account signal\n"}`, `{"type":"complete"}`)
	testCtx := configureRemoteDaemonForTest(t, server.URL)
	_ = testCtx

	var stdout bytes.Buffer
	cmd := newSyncBeeperCmd()
	cmd.SetContext(testCtx)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stdout)
	cmd.SetArgs([]string{
		"--account", "signal",
		"--account", "telegram",
		"--full",
		"--limit", "25",
	})

	require.NoError(t, cmd.Execute(), "sync-beeper")
	assert.Equal(1, int(requests.Load()), "runner endpoint calls")
	assert.Contains(stdout.String(), "Syncing Beeper account signal")
}

func TestAddBeeperCommandForwardsTokenEnv(t *testing.T) {
	assert := assert.New(t)

	server, requests := newDaemonCLIRunnerTestServer(t, func(req daemonCLIRunTestRequest) {
		assert.Equal([]string{"add-beeper"}, req.Args, "args")
		assert.Equal("test-token-123", req.Env[clirun.EnvBeeperToken], "token env forwarded")
	}, `{"type":"stdout","data":"Added signal\n"}`, `{"type":"complete"}`)
	testCtx := configureRemoteDaemonForTest(t, server.URL)
	_ = testCtx
	t.Setenv(clirun.EnvBeeperToken, "test-token-123")

	var stdout bytes.Buffer
	cmd := newAddBeeperCmd()
	cmd.SetContext(testCtx)
	cmd.SetOut(&stdout)
	cmd.SetErr(&stdout)
	cmd.SetArgs([]string{})

	// The test harness runs in remote-daemon mode, so the local Beeper
	// Desktop preflight is skipped and validation is deferred to the daemon.
	require.NoError(t, cmd.Execute(), "add-beeper")
	assert.Equal(1, int(requests.Load()), "runner endpoint calls")
	assert.Contains(stdout.String(), "Added signal")
}

func TestScheduledBeeperAttemptsRotateWhenEveryAccountStops(t *testing.T) {
	rotation := &scheduledAccountRotation{}
	var attempted []string
	for range 3 {
		require.NoError(t, runScheduledAccountAttempts(t.Context(), sourceTypeBeeper, cooperativeAccountPreemption, []string{"a", "b", "c"}, rotation, nil,
			func(id string) (bool, error) {
				attempted = append(attempted, id)
				return true, nil
			}, func() error { return nil }))
	}
	assert.Equal(t, []string{"a", "b", "c"}, attempted, "each stopped account yields the next tick")
}

func TestScheduledBeeperHistoryOnlyDoesNotWarnOrClearMarker(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := testutil.NewTestStore(t)
	history, err := st.GetOrCreateSource(sourceTypeBeeper, "historical-example")
	require.NoError(err)
	_, err = st.GetOrCreateSource(sourceTypeBeeper, "live-example")
	require.NoError(err)
	value := true
	_, err = st.UpdateSourceSettingsContext(t.Context(), history.ID, store.SourceSettingsUpdate{HistoryOnly: &value})
	require.NoError(err)
	require.NoError(st.SetArchiveMarker(t.Context(), store.BeeperReanchorMarkerKey(history.ID), "synthetic verification required"))
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	eligible, err := filterBeeperAccounts(t.Context(), st, []string{history.Identifier, "live-example"}, true)
	require.NoError(err)
	require.Len(eligible, 1)
	assert.Equal("live-example", eligible[0].Identifier)
	assert.NotContains(logs.String(), "skipping scheduled Beeper sync")
	_, marked, err := st.GetArchiveMarker(t.Context(), store.BeeperReanchorMarkerKey(history.ID))
	require.NoError(err)
	assert.True(marked)
	_, err = resolveBeeperSyncAccounts(t.Context(), st, []string{history.Identifier}, testConfigValue())
	require.Error(err, "manual sync requires clearing history-only first")
}

func TestBeeperBackfillIncludesHistoryOnlyAccounts(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("beeper", "signal-history")
	require.NoError(err)
	historyOnly := true
	_, err = st.UpdateSourceSettingsContext(t.Context(), source.ID, store.SourceSettingsUpdate{HistoryOnly: &historyOnly})
	require.NoError(err)
	for _, selection := range [][]string{nil, {source.Identifier}} {
		accounts, err := resolveBeeperAccounts(t.Context(), st, selection, testConfigValue(), true)
		require.NoError(err)
		assert.Equal([]string{source.Identifier}, accounts)
	}
}

func beeperStateFixture(t *testing.T, newChat bool) (*config.Config, *store.Store, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var imports, listings atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/chats/archived/messages/archived-message" || r.URL.Path == "/v1/chats/unread/messages/unread-message" {
			_, _ = w.Write([]byte(`{"id":"fixture","timestamp":"2026-01-01T00:00:00Z"}`))
			return
		}
		if r.URL.Path == "/v1/chats/new/messages/new-message" {
			_, _ = w.Write([]byte(`{"id":"new-message","timestamp":"2026-02-01T00:00:00Z"}`))
			return
		}
		if r.URL.Path == "/v1/chats/new/messages" {
			_, _ = w.Write([]byte(`{"items":[{"id":"new-message","chatID":"new","accountID":"ready","senderID":"sender","timestamp":"2026-02-01T00:00:00Z","sortKey":"1","type":"TEXT","text":"Example"}],"hasMore":false,"oldestCursor":"1","newestCursor":"1"}`))
			return
		}
		if r.URL.Path != "/v1/chats/search" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("accountIDs") != "" {
			imports.Add(1)
			if r.URL.Query().Get("accountIDs") == "broken" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if newChat {
				_, _ = w.Write([]byte(`{"items":[{"id":"new","title":"New","accountID":"ready","network":"Signal","type":"single","lastActivity":"2026-02-01T00:00:00Z","unreadCount":2}],"hasMore":false}`))
				return
			}
			_, _ = w.Write([]byte(`{"items":[],"hasMore":false}`))
			return
		}
		if listings.Add(1) > 1 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"new","unreadCount":2},{"id":"archived","isArchived":true},{"id":"unread","isArchived":false,"isMarkedUnread":true,"unreadCount":0},{"id":"excluded","isArchived":true}],"hasMore":false}`))
	}))
	t.Cleanup(server.Close)
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.Beeper.URL = server.URL
	cfg.Beeper.ExcludeAccounts = []string{"excluded-account"}
	require.NoError(t, beeper.SaveToken(cfg.TokensDir(), "synthetic-token"))
	st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
	for account, chats := range map[string][]string{"ready": {"archived", "unread"}, "excluded-account": {"excluded"}} {
		src, err := st.GetOrCreateSource(sourceTypeBeeper, account)
		require.NoError(t, err)
		for _, chat := range chats {
			conv, err := st.EnsureConversationWithType(src.ID, chat, "direct_chat", chat)
			require.NoError(t, err)
			_, err = st.UpsertMessage(&store.Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: chat + "-message", MessageType: "beeper", SentAt: sql.NullTime{Time: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Valid: true}})
			require.NoError(t, err)
		}
	}

	return cfg, st, &imports, &listings
}

func TestScheduledBeeperConversationState(t *testing.T) {
	cfg, st, imports, listings := beeperStateFixture(t, true)
	cfg.Analytics.AutoBuildCache = false
	ctx := withInvocation(t.Context(), testInvocationWithConfig(cfg))
	old := scheduledBeeperState
	t.Cleanup(func() { scheduledBeeperState = old })
	scheduledBeeperState = rate.NewLimiter(rate.Every(5*time.Minute), 1)
	require.NoError(t, runConfiguredBeeperSync(ctx, st))
	live := query.NewLiveExploreEngine(st.DB(), cfg.DatabaseDSN())
	t.Cleanup(func() { _ = live.Close() })
	rows, err := live.ListConversations(ctx, query.TextFilter{ReadState: "unread"})
	require.NoError(t, err)
	require.Len(t, rows, 2)
	counts := make(map[string]*int64)
	for _, row := range rows {
		counts[row.Title] = row.UnreadCount
	}
	assert.Equal(t, map[string]*int64{"New": new(int64(2)), "unread": new(int64(0))}, counts)
	first := imports.Load()
	require.Positive(t, first)
	require.NoError(t, runConfiguredBeeperSync(ctx, st))
	assert.Equal(t, int32(1), listings.Load())
	assert.Greater(t, imports.Load(), first)
	// Simulate a new interval. The second unfiltered listing fails.
	scheduledBeeperState = rate.NewLimiter(rate.Every(5*time.Minute), 1)
	second := imports.Load()
	require.NoError(t, runConfiguredBeeperSync(ctx, st))
	assert.Equal(t, int32(2), listings.Load())
	assert.Greater(t, imports.Load(), second)
}
