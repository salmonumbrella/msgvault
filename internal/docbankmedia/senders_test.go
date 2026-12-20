package docbankmedia

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSyncSenderRequiresMatchingProbe(t *testing.T) {
	for _, response := range []string{
		`{"protocol":"other","content_version_id":"version","message_ref":"ref","revision":0}`,
		`{"protocol":"msgvault-sender/v1","content_version_id":"other","message_ref":"ref","revision":0}`,
		`{"protocol":"msgvault-sender/v1","content_version_id":"version","message_ref":"other","revision":0}`,
		`{"protocol":"msgvault-sender/v1","content_version_id":"version","message_ref":"ref"}`,
	} {
		var calls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			data, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.NotContains(t, string(data), `"sender"`)
			assert.NotContains(t, string(data), "private@example.org")
			_, _ = io.WriteString(w, response)
		}))
		t.Cleanup(srv.Close)
		c, err := NewClient(srv.URL, nil)
		require.NoError(t, err)
		err = c.SyncSender(t.Context(), SenderOccurrence{VersionID: "version", MessageRef: "ref"}, AttachmentSender{Kind: "email", Value: "private@example.org"})
		assert.ErrorIs(t, err, ErrInvalidReceipt)
		assert.Equal(t, int32(1), calls.Load())
	}
}

// Three clients observe the same empty occurrence. The withdrawal arrives
// first, its duplicate is idempotent, and the delayed insertion must fail.
func TestSyncSenderWithdrawalFencesLateInsert(t *testing.T) {
	occurrence := SenderOccurrence{
		NodeID: 8, VersionID: "a1478e96-3e62-4c97-a1d6-d359c2cfd640",
		BlobHash:  "a7a33eee492e2068eb5a42beb357a88b69e981f1166911d05c89b40df94dda20",
		ArchiveID: strings.Repeat("a", 64), MessageRef: strings.Repeat("b", 64),
	}
	var probes, writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		var body struct {
			Sender *struct {
				AttachmentSender
				Revision *int64 `json:"revision"`
			} `json:"sender"`
		}
		assert.NoError(t, json.Unmarshal(data, &body))
		revision := 0
		if body.Sender == nil {
			// Replay the original probe response for each delayed write.
			probes.Add(1)
		} else {
			assert.Equal(t, new(int64), body.Sender.Revision)
			if writes.Add(1) == 3 {
				assert.Equal(t, "email", body.Sender.Kind)
				w.WriteHeader(http.StatusPreconditionFailed)
				return
			}
			assert.Equal(t, AttachmentSender{Kind: "withdrawn"}, body.Sender.AttachmentSender)
			revision = 1
		}
		_, _ = fmt.Fprintf(w, `{"protocol":"msgvault-sender/v1","content_version_id":%q,"message_ref":%q,"revision":%d}`, occurrence.VersionID, occurrence.MessageRef, revision)
	}))
	t.Cleanup(srv.Close)
	c, err := NewClient(srv.URL, nil)
	require.NoError(t, err)
	for range 2 {
		require.NoError(t, c.SyncSender(t.Context(), occurrence, AttachmentSender{Kind: "withdrawn"}))
	}
	err = c.SyncSender(t.Context(), occurrence, AttachmentSender{Kind: "email", Value: "late@example.org"})
	var failure *HTTPError
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, http.StatusPreconditionFailed, failure.Status)
	assert.Equal(t, int32(3), probes.Load())
	assert.Equal(t, int32(3), writes.Load())
}
