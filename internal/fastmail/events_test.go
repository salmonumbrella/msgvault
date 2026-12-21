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

const emailChange = `{"@type":"StateChange","changed":{"a":{"Email":"1"}}}`

func TestWatchMailEvents(t *testing.T) {
	const state = "event: state\ndata: "
	for _, tc := range []struct {
		name, body string
		wakes      int
	}{
		{"Email", "event: state\r\nid: x\r\ndata: " + emailChange + "\r\n\r\n", 1},
		{"Mailbox", state + `{"@type":"StateChange",
data: "changed":{"a":{"Mailbox":"3"}}}

`, 1},
		{"heartbeat", ": heartbeat\n\nevent: ping\ndata: " + emailChange + "\n\n", 0},
		{"malformed", state + "garbage\n\n", 0},
		{"other account", state + `{"@type":"StateChange","changed":{"other":{"Email":"a"}}}` + "\n\n", 0},
		{"other type", state + `{"@type":"StateChange","changed":{"a":{"Email":"","Thread":"b"}}}` + "\n\n", 0},
		{"other event", state + `{"@type":"Other","changed":{"a":{"Email":"a"}}}` + "\n\n", 0},
		{"truncated", state + emailChange + "\n", 0},
		{"oversized", state + strings.Repeat(" ", 1<<20) + emailChange + "\n\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requested atomic.Bool
			srv := newTestServer(t, mailSession, func(w http.ResponseWriter, r *http.Request) {
				requested.Store(true)
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "text/event-stream", r.Header.Get("Accept"))
				assert.Equal(t, "Email,Mailbox", r.URL.Query().Get("types"))
				assert.Equal(t, "no", r.URL.Query().Get("closeafter"))
				assert.Equal(t, "60", r.URL.Query().Get("ping"))
				w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
				_, _ = io.WriteString(w, tc.body)
			})
			wakes := 0
			err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), nil, func() { wakes++ })
			require.True(t, requested.Load())
			require.ErrorIs(t, err, io.ErrUnexpectedEOF)
			assert.Equal(t, tc.wakes, wakes)
		})
	}
}

func TestWatchMailHTTPFailures(t *testing.T) {
	for _, stage := range []string{"/session", "/events"} {
		statuses := []int{401, 403, 429, 503}
		if stage == "/session" {
			statuses = append(statuses, http.StatusOK) // malformed session JSON
		} else {
			statuses = append(statuses, http.StatusFound)
		}
		for _, status := range statuses {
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
				err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), nil, func() { t.Error("unexpected hint") })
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
	for _, media := range [][]string{{"text/plain"}, {"text/event-stream, application/json"}, {"text/event-stream", "application/json"}} {
		t.Run(strings.Join(media, "+"), func(t *testing.T) {
			srv := newTestServer(t, mailSession, func(w http.ResponseWriter, r *http.Request) {
				for _, value := range media {
					w.Header().Add("Content-Type", value)
				}
				_, _ = io.WriteString(w, "event: state\ndata: "+emailChange+"\n\n")
			})
			err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), nil, func() { t.Error("invalid media response dispatched") })
			require.ErrorContains(t, err, "invalid JMAP event stream response")
		})
	}
}

func TestWatchMailRejectsUntrustedStream(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("cross-origin request") }))
	defer other.Close()
	srv := newTestServer(t, func(string) sessionResponse { return mailSession(other.URL) }, nil)
	err := newClient(testToken, srv.Client(), srv.URL+"/session").WatchMail(t.Context(), nil, func() { t.Error("unexpected hint") })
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
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Errorf("flush ping: %v", err)
					return
				}
				if timeout == time.Minute {
					cancel()
				}
				<-r.Context().Done()
			}))
			defer srv.Close()
			client := newClient(testToken, srv.Client(), srv.URL)
			err := client.readEvents(ctx, srv.URL, "a", nil, func() { t.Error("unexpected hint") }, timeout)
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}
