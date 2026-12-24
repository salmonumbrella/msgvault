package msmail

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/msgraph"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestMSMailWakeReadOnly(t *testing.T) {
	require := require.New(t)
	st := testutil.NewTestStore(t)
	f := newFakeGraph(t)
	c := NewClient(f.srv.URL, func(context.Context) (string, error) { return "tok", nil }, 1000)
	src, err := st.GetOrCreateSource(SourceType, "me@example.com")
	require.NoError(err)
	check := func(want bool) {
		t.Helper()
		got, err := c.Changed(t.Context(), st, src.ID)
		require.NoError(err)
		require.Equal(want, got)
	}
	check(false)
	f.put("receipt", "archive")
	_, err = f.sync(t, st)
	require.NoError(err)
	before, err := st.GetLastSuccessfulSync(src.ID)
	require.NoError(err)
	calls, walks := f.mimeCalls.Load(), f.walkStarts.Load()
	check(false)
	f.expired["inbox"] = true
	check(false)
	f.remove("receipt")
	check(true)
	check(true)
	after, err := st.GetLastSuccessfulSync(src.ID)
	require.NoError(err)
	require.Equal(before, after)
	require.Equal(calls, f.mimeCalls.Load())
	require.Equal(walks, f.walkStarts.Load())
	sum, err := f.sync(t, st)
	require.NoError(err)
	require.Equal(1, sum.Deleted)
	check(false)

	f.put("receipt", "inbox")
	check(true)
	// Inbox advances before the later Archive folder fails even on a fresh walk.
	f.gone["archive"] = true
	_, err = f.sync(t, st)
	require.ErrorIs(err, msgraph.ErrGone)
	require.Contains(state(t, st), "receipt")
	latest, err := st.GetLatestSync(src.ID)
	require.NoError(err)
	require.Equal(store.SyncStatusFailed, latest.Status)
	check(false)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`UPDATE sync_runs SET completed_at = ? WHERE id = ?`), time.Now().UTC().Add(-16*time.Minute), latest.ID)
	require.NoError(err)
	check(true)

	delete(f.gone, "archive")
	_, err = f.sync(t, st)
	require.NoError(err)
	check(false)
	f.put("next", "inbox")
	check(true)
	// Keep the running row latest by started_at even when it is a day old.
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`UPDATE sync_runs SET started_at = ? WHERE source_id = ?`), time.Now().UTC().Add(-48*time.Hour), src.ID)
	require.NoError(err)
	running, err := st.StartSync(src.ID, SourceType)
	require.NoError(err)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`UPDATE sync_runs SET started_at = ? WHERE id = ?`), time.Now().UTC().Add(-24*time.Hour), running)
	require.NoError(err)
	check(false)
}

func TestMSMailWakePages(t *testing.T) {
	require := require.New(t)
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource(SourceType, "owner@example.test")
	require.NoError(err)
	run, err := st.StartSync(src.ID, SourceType)
	require.NoError(err)
	require.NoError(st.CompleteSyncAndPreserveSourceCursorContext(t.Context(), run, src.ID,
		`{"old":"/bad","walk":"walk:/bad","archive":"mailbox-state-v1:/start"}`))
	var removed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			_, _ = fmt.Fprint(w, `{"value":[],"@odata.nextLink":"/end"}`)
		case "/end":
			if !removed.Load() {
				http.NotFound(w, r)
				return
			}
			_, _ = fmt.Fprint(w, `{"value":[{"id":"a","@removed":{"reason":"deleted"}}]}`)
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer server.Close()
	c := NewClient(server.URL, func(context.Context) (string, error) { return "tok", nil }, 1000)
	got, err := c.Changed(t.Context(), st, src.ID)
	require.NoError(err)
	require.False(got)
	removed.Store(true)
	got, err = c.Changed(t.Context(), st, src.ID)
	require.NoError(err)
	require.True(got)
}

func TestImportRemovedSource(t *testing.T) {
	require := require.New(t)
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource(SourceType, "owner@example.test")
	require.NoError(err)
	require.NoError(st.RemoveSource(src.ID))
	f := newFakeGraph(t)
	c := NewClient(f.srv.URL, func(context.Context) (string, error) { return "tok", nil }, 1000)
	_, err = Import(t.Context(), st, c, Options{Source: src, Email: src.Identifier, AttachmentsDir: t.TempDir()}, slog.Default())
	require.Error(err)
	_, err = st.GetSourceByTypeAndIdentifier(t.Context(), SourceType, src.Identifier)
	require.ErrorIs(err, store.ErrSourceNotFound)
}

func pendingGraphWake(t *testing.T) (*store.Store, *store.Source, *Client) {
	t.Helper()
	st := testutil.NewTestStore(t)
	f := newFakeGraph(t)
	_, err := f.sync(t, st)
	require.NoError(t, err)
	src, err := st.GetOrCreateSource(SourceType, "me@example.com")
	require.NoError(t, err)
	f.put("next", "inbox")
	c := NewClient(f.srv.URL, func(context.Context) (string, error) { return "tok", nil }, 1000)
	return st, src, c
}

func TestMSMailWakeAfterMboxImport(t *testing.T) {
	st, src, c := pendingGraphWake(t)
	run, err := st.StartSync(src.ID, "import-mbox")
	require.NoError(t, err)
	require.NoError(t, st.CompleteSyncAndPreserveSourceCursorContext(t.Context(), run, src.ID, "offset:42"))
	changed, err := c.Changed(t.Context(), st, src.ID)
	require.NoError(t, err)
	assert.True(t, changed)
}

func TestMSMailWakeAbandonedSync(t *testing.T) {
	st, src, c := pendingGraphWake(t)
	ctx := t.Context()
	execution, err := st.AcquireSyncExecutionContext(ctx, src.ID)
	require.NoError(t, err)
	run, err := execution.StartSyncContext(ctx, SourceType, "")
	require.NoError(t, err)
	require.NoError(t, execution.Release())
	changed, err := c.Changed(ctx, st, src.ID)
	require.NoError(t, err)
	assert.False(t, changed)
	latest, err := st.GetLatestSync(src.ID)
	require.NoError(t, err)
	assert.Equal(t, store.SyncStatusFailed, latest.Status)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE sync_runs SET completed_at = ? WHERE id = ?`), time.Now().UTC().Add(-15*time.Minute), run)
	require.NoError(t, err)
	changed, err = c.Changed(ctx, st, src.ID)
	require.NoError(t, err)
	assert.True(t, changed)
}
