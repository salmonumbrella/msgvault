package msmail

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
}

func TestMSMailWakePages(t *testing.T) {
	require := require.New(t)
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource(SourceType, "owner@example.test")
	require.NoError(err)
	run, err := st.StartSync(src.ID, SourceType)
	require.NoError(err)
	require.NoError(st.CompleteSyncAndPreserveSourceCursorContext(t.Context(), run, src.ID,
		`{"retry:1":"mailbox-state-v1:/bad","old":"/bad","walk":"walk:/bad","empty":"mailbox-state-v1:","archive":"mailbox-state-v1:/start"}`))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/start":
			_, _ = fmt.Fprint(w, `{"value":[],"@odata.nextLink":"/end"}`)
		case "/end":
			_, _ = fmt.Fprint(w, `{"value":[{"id":"a","@removed":{"reason":"deleted"}}]}`)
		default:
			assert.Fail(t, "unexpected request", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer server.Close()
	c := NewClient(server.URL, func(context.Context) (string, error) { return "tok", nil }, 1000)
	got, err := c.Changed(t.Context(), st, src.ID)
	require.NoError(err)
	require.True(got)
}

func TestMSMailWakeRequestBudget(t *testing.T) {
	for _, order := range []string{"probe-first", "download-first", "no-probe"} {
		t.Run(order, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				// Hold each request at the token callback, before any network I/O.
				started := make(chan struct{}, 8)
				token := func(ctx context.Context) (string, error) { started <- struct{}{}; <-ctx.Done(); return "", ctx.Err() }
				probe := NewClient("https://example.test", token, 1000)
				s := syncer{c: NewClient("https://example.test", token, 1000), opts: Options{ReserveProbe: order != "no-probe"}}
				scan := func() { _, _ = probe.DeltaPage(ctx, "/delta") }
				if order == "probe-first" {
					go scan()
					synctest.Wait()
				}
				done := make(chan error, 1)
				go func() {
					done <- s.download(ctx, "archive", []DeltaMessage{{ID: "a"}, {ID: "b"}, {ID: "c"}, {ID: "d"}, {ID: "e"}})
				}()
				synctest.Sleep(time.Second)
				if order == "download-first" {
					go scan()
				}
				synctest.Wait()
				require.Len(t, started, 4)
				cancel()
				require.ErrorIs(t, <-done, context.Canceled)
			})
		})
	}
}
