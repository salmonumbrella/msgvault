package gmail

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSendWire(t *testing.T) {
	raw := []byte("From: alias@example.org\r\nTo: to@example.org\r\nBcc: blind@example.org\r\nContent-Type: application/octet-stream\r\n\r\n\xfb\xff")
	encoded := base64.URLEncoding.EncodeToString(raw)
	for _, tc := range []struct {
		name, thread string
		draft        bool
	}{
		{"fresh", "", false},
		{"reply", "t1", false},
		{"draft", "t1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := newDraftTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 && tc.draft {
					assert.Equal(t, http.MethodGet, r.Method)
					assert.Equal(t, "/gmail/v1/users/me/drafts/d1?format=raw", r.URL.RequestURI())
					_, _ = fmt.Fprintf(w, `{"id":"d1","message":{"id":"m1","threadId":"t1","raw":"%s"}}`, encoded)
					return
				}
				assert.Equal(t, http.MethodPost, r.Method)
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				message := fmt.Sprintf(`{"threadId":"t1","raw":"%s"}`, encoded)
				if tc.thread == "" {
					message = fmt.Sprintf(`{"raw":"%s"}`, encoded)
				}
				if tc.draft {
					assert.Equal(t, "/gmail/v1/users/me/drafts/send", r.URL.Path)
					assert.JSONEq(t, `{"id":"d1","message":`+message+`}`, string(body))
				} else {
					assert.Equal(t, "/gmail/v1/users/me/messages/send", r.URL.Path)
					assert.JSONEq(t, message, string(body))
				}
				_, _ = io.WriteString(w, `{"id":"sent","threadId":"returned"}`)
			}))
			var got *MessageID
			var err error
			if tc.draft {
				got, err = client.SendDraft(t.Context(), Draft{ID: "d1", Message: RawMessage{ID: "m1", ThreadID: "t1", Raw: raw}})
				assert.Equal(t, int32(2), calls.Load())
			} else {
				got, err = client.SendMessage(t.Context(), raw, tc.thread)
				assert.Equal(t, int32(1), calls.Load())
			}
			require.NoError(t, err)
			assert.Equal(t, &MessageID{ID: "sent", ThreadID: "returned"}, got)
		})
	}
}

func TestSendDraftRequiresReviewedRevision(t *testing.T) {
	for _, tc := range []struct {
		name, id, thread, raw, code string
	}{
		{"message", "other", "t1", "body", "draft_changed"},
		{"thread", "m1", "other", "body", "draft_changed"},
		{"content", "m1", "t1", "edited", "draft_changed"},
		{"absent", "", "", "", "draft_absent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newDraftTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				if tc.id == "" {
					http.NotFound(w, r)
					return
				}
				_, _ = fmt.Fprintf(w, `{"id":"d1","message":{"id":"%s","threadId":"%s","raw":"%s"}}`,
					tc.id, tc.thread, base64.URLEncoding.EncodeToString([]byte(tc.raw)))
			}))
			got, err := client.SendDraft(t.Context(), Draft{ID: "d1", Message: RawMessage{ID: "m1", ThreadID: "t1", Raw: []byte("body")}})
			require.Nil(t, got)
			var write *DraftWriteError
			require.ErrorAs(t, err, &write)
			assert.Equal(t, DraftStateRejected, write.State)
			assert.Equal(t, tc.code, write.Code)
		})
	}
}

func TestSendAmbiguityDoesNotReplay(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 307, ""},
		{"permanent redirect", 308, ""},
		{"request timeout", 408, ""},
		{"unavailable", 503, ""},
		{"malformed", 200, "{"},
		{"missing thread", 200, `{"id":"sent"}`},
		{"missing message", 200, `{"threadId":"t"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			client := newDraftTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", "/replay")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			got, err := client.SendMessage(t.Context(), []byte("body"), "")
			assert.Nil(t, got)
			require.ErrorIs(t, err, errWriteOutcomeUnknown)
			assert.Equal(t, int32(1), calls.Load())
		})
	}
}

func TestSendDraftTimeoutDoesNotReplay(t *testing.T) {
	var calls int
	client := newDraftMutationClient(draftRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method == http.MethodGet {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(`{"id":"d1","message":{"id":"m1","threadId":"t1","raw":"Ym9keQ=="}}`))}, nil
		}
		return nil, context.DeadlineExceeded
	}))
	got, err := client.SendDraft(t.Context(), Draft{ID: "d1", Message: RawMessage{ID: "m1", ThreadID: "t1", Raw: []byte("body")}})
	assert.Nil(t, got)
	var write *DraftWriteError
	require.ErrorAs(t, err, &write)
	assert.Equal(t, DraftStateRemoteUnknown, write.State)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, 2, calls)
}

func TestSendMessageRejectedDoesNotReplay(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusTooManyRequests} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			client := newDraftTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(status)
			}))
			got, err := client.SendMessage(t.Context(), []byte("body"), "")
			assert.Nil(t, got)
			var write *DraftWriteError
			require.ErrorAs(t, err, &write)
			assert.Equal(t, DraftStateRejected, write.State)
			assert.Equal(t, "provider_rejected", write.Code)
			assert.Equal(t, int32(1), calls.Load())
		})
	}
}

func TestSendInterruptedReceiptDoesNotReplay(t *testing.T) {
	var calls int
	client := newDraftMutationClient(draftRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		body := io.MultiReader(strings.NewReader(`{"id":"sent",`), iotest.ErrReader(io.ErrUnexpectedEOF))
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(body)}, nil
	}))
	got, err := client.SendMessage(t.Context(), []byte("body"), "")
	assert.Nil(t, got)
	require.ErrorIs(t, err, errWriteOutcomeUnknown)
	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Equal(t, 1, calls)
}

func TestSendMessageCancelledBeforeDispatch(t *testing.T) {
	var calls int
	client := newDraftMutationClient(draftRoundTripFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, context.Canceled
	}))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	got, err := client.SendMessage(ctx, []byte("body"), "")
	assert.Nil(t, got)
	var write *DraftWriteError
	require.ErrorAs(t, err, &write)
	assert.Equal(t, DraftStateCancelled, write.State)
	require.ErrorIs(t, err, context.Canceled)
	assert.Equal(t, 0, calls)
}
