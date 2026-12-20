package fastmail

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func mailSession(base string) sessionResponse {
	return sessionResponse{
		EventSourceURL: base + "/jmap{?types,closeafter,ping}",
		Capabilities:   capabilitySet(CoreCapability, mailCapability),
		Accounts: map[string]sessionAccount{
			"a":     {AccountCapabilities: capabilitySet(mailCapability)},
			"other": {AccountCapabilities: capabilitySet(mailCapability)},
		},
		PrimaryAccounts: map[string]string{mailCapability: "a"},
	}
}

func TestWatchMailEvents(t *testing.T) {
	const mail = `{"@type":"StateChange","changed":{"a":{"Email":"1","Mailbox":"2"}}}`
	srv := newTestServer(t, mailSession, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))
		assert.Equal(t, "Email,Mailbox", r.URL.Query().Get("types"))
		assert.Equal(t, "no", r.URL.Query().Get("closeafter"))
		assert.Equal(t, "60", r.URL.Query().Get("ping"))
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		_, _ = io.WriteString(w, ": heartbeat\n\nevent: ping\ndata: "+mail+"\n\n")
		for _, data := range []string{
			"garbage",
			`{"@type":"StateChange","changed":{"other":{"Email":"a"}}}`,
			`{"@type":"StateChange","changed":{"a":{"Email":"","Thread":"b"}}}`,
			`{"@type":"Other","changed":{"a":{"Email":"a"}}}`,
		} {
			_, _ = io.WriteString(w, "event: state\ndata: "+data+"\n\n")
		}
		_, _ = io.WriteString(w, "event: state\r\nid: x\r\ndata: "+mail+"\r\n\r\n"+
			`event: state
data: {"@type":"StateChange",
data: "changed":{"a":{"Mailbox":"3"}}}

event: state
data: `+mail+"\n")
	})
	wakes := 0
	err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), func() { wakes++ })
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, 2, wakes)
}

func TestWatchMailHTTPFailures(t *testing.T) {
	for _, stage := range []string{"/session", "/events"} {
		for _, status := range []int{401, 403, 429, 503, 302, 200} {
			t.Run(stage+"/"+http.StatusText(status), func(t *testing.T) {
				var redirected atomic.Bool
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case stage:
						w.Header().Set("Location", "/redirect")
						http.Error(w, "private provider text", status)
					case "/session":
						session := mailSession("")
						session.EventSourceURL = "/events"
						assert.NoError(t, writeJSON(w, session))
					default:
						redirected.Store(true)
					}
				}))
				defer srv.Close()
				err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), func() { t.Error("unexpected hint") })
				require.Error(t, err)
				assert.NotContains(t, err.Error(), "private provider text")
				assert.False(t, redirected.Load())
				if status == 401 || status == 403 {
					assert.ErrorIs(t, err, ErrAccessDenied)
				} else {
					assert.NotErrorIs(t, err, ErrAccessDenied)
				}
			})
		}
	}
}

func TestWatchMailRejectsUntrustedStream(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("cross-origin request") }))
	defer other.Close()
	srv := newTestServer(t, func(string) sessionResponse { return mailSession(other.URL) }, nil)
	err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), func() { t.Error("unexpected hint") })
	require.ErrorContains(t, err, "cross-origin")
}

func TestWatchMailSilenceAndCancellation(t *testing.T) {
	for _, timeout := range []time.Duration{100 * time.Millisecond, time.Minute} {
		t.Run(timeout.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, ": ping\n\n")
				w.(http.Flusher).Flush()
				if timeout == time.Minute {
					cancel()
				}
				<-r.Context().Done()
			}))
			defer srv.Close()
			client := newClient(testToken, srv.Client(), srv.URL)
			err := client.readEvents(ctx, srv.URL, "a", func() { t.Error("unexpected hint") }, timeout)
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

func TestWatchMailOversizedRecord(t *testing.T) {
	srv := newTestServer(t, mailSession, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: state\ndata: "+strings.Repeat(" ", 1<<20)+`{"@type":"StateChange","changed":{"a":{"Email":"1"}}}`+"\n\n")
	})
	err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), func() { t.Error("oversized event dispatched") })
	require.Error(t, err)
}

func TestWatchMailRejectsMixedContentType(t *testing.T) {
	srv := newTestServer(t, mailSession, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream, application/json")
		_, _ = io.WriteString(w, "event: state\ndata: "+`{"@type":"StateChange","changed":{"a":{"Email":"1"}}}`+"\n\n")
	})
	err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), func() { t.Error("mixed media response dispatched") })
	require.ErrorContains(t, err, "invalid JMAP event stream response")
}
