package beeper

import (
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
)

func TestAttachmentMirrorSenderLifecycle(t *testing.T) {
	ctx := t.Context()
	r := newMirrorRig(t)
	st := r.f.Store
	hash := r.add(ctx, "first.pdf", "application/pdf", []byte("shared synthetic document"))
	r.add(ctx, "second.pdf", "application/pdf", []byte("shared synthetic document"))
	email, err := st.EnsureParticipantContext(ctx, "sender@example.org", "Private Name", "example.org")
	require.NoError(t, err)
	handle, err := st.EnsureParticipantByIdentifierContext(ctx, "telegram", "example_user", "Other Name")
	require.NoError(t, err)
	sent := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.FixedZone("offset", -8*3600))
	_, err = st.DB().ExecContext(ctx, st.Rebind(`
		UPDATE messages SET sender_id = CASE WHEN source_message_id = 'message-1'
			THEN CAST(? AS BIGINT) ELSE CAST(? AS BIGINT) END,
			sent_at = ?, subject = 'Private Subject'`), email, handle, sent)
	require.NoError(t, err)
	require.NoError(t, r.runBatch(ctx)) // Upload consent alone sends only the file.
	r.worker.options.AttachmentSenderConsent = true
	const version = "a1478e96-3e62-4c97-a1d6-d359c2cfd640"
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE docbank_attachment_deliveries SET version_id=?`), version)
	require.NoError(t, err)
	archive, err := st.ArchiveUIDContext(ctx)
	require.NoError(t, err)
	type request struct {
		docbankmedia.SenderOccurrence

		Sender *struct {
			docbankmedia.AttachmentSender

			Revision int64 `json:"revision"`
		} `json:"sender"`
	}
	var mu sync.Mutex
	var claims []request
	var probes int
	previous := map[string]docbankmedia.AttachmentSender{}
	revisions := map[string]int64{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, "POST", req.Method)
		assert.Equal(t, "/api/v1/people/msgvault-sender", req.URL.Path)
		data, err := io.ReadAll(req.Body)
		assert.NoError(t, err)
		var body request
		assert.NoError(t, json.Unmarshal(data, &body, json.RejectUnknownMembers(true)))
		assert.Equal(t, archive, body.ArchiveID)
		assert.Equal(t, version, body.VersionID)
		assert.Equal(t, hash, body.BlobHash)
		assert.Positive(t, body.NodeID)
		assert.Regexp(t, "^[0-9a-f]{64}$", body.MessageRef)
		if body.Sender == nil {
			probes++
		} else {
			assert.Equal(t, revisions[body.MessageRef], body.Sender.Revision)
			if previous[body.MessageRef] != body.Sender.AttachmentSender {
				previous[body.MessageRef] = body.Sender.AttachmentSender
				revisions[body.MessageRef]++
			}
			claims = append(claims, body)
		}
		_, _ = fmt.Fprintf(w, `{"protocol":"msgvault-sender/v1","message_ref":%q,"content_version_id":%q,"revision":%d}`, body.MessageRef, version, revisions[body.MessageRef])
	}))
	t.Cleanup(srv.Close)
	r.worker.client, err = docbankmedia.NewClient(srv.URL, nil)
	require.NoError(t, err)
	run := func(want int) []request {
		t.Helper()
		// Start the next scheduled rotation without waiting a minute.
		key := "docbank-senders:dest"
		before, err := st.LoadDocbankAttachmentScan(ctx, key)
		require.NoError(t, err)
		after := before
		after.NextFullScanAt = time.Time{}
		swapped, err := st.AdvanceDocbankAttachmentScan(ctx, key, before, after)
		require.NoError(t, err)
		require.True(t, swapped)
		require.NoError(t, r.runBatch(ctx))
		mu.Lock()
		defer mu.Unlock()
		got := claims
		claims = nil
		assert.Equal(t, want, probes)
		probes = 0
		require.Len(t, got, want)
		return got
	}
	first := run(2)
	assert.NotEqual(t, first[0].MessageRef, first[1].MessageRef)
	run(0)
	assert.Equal(t, docbankmedia.AttachmentSender{Kind: "email", Value: "sender@example.org", SentAt: "2026-01-02T11:04:05.123456Z"}, first[0].Sender.AttachmentSender)
	assert.Equal(t, "handle", first[1].Sender.Kind)
	assert.Equal(t, "telegram/example_user", first[1].Sender.Value)
	a, created, err := st.CreatePersonFromParticipantContext(ctx, email)
	require.NoError(t, err)
	require.True(t, created)
	b, _, err := st.CreatePersonFromParticipantContext(ctx, handle)
	require.NoError(t, err)
	promoted := run(2)
	assert.Equal(t, first[0].MessageRef, promoted[0].MessageRef)
	assert.Equal(t, "vcard_uid", promoted[0].Sender.Kind)
	assert.Equal(t, a.VCardUID, promoted[0].Sender.Value)
	require.NoError(t, st.DeletePersonContext(ctx, a.ID, a.Revision))
	assert.Equal(t, first[0].Sender.AttachmentSender, run(1)[0].Sender.AttachmentSender)
	a, _, err = st.CreatePersonFromParticipantContext(ctx, email)
	require.NoError(t, err)
	_, err = st.MergePersonsContext(ctx, store.PersonMergeRequest{
		SurvivorID: b.ID, AbsorbedID: a.ID,
		ExpectedSurvivorRevision: b.Revision, ExpectedAbsorbedRevision: a.Revision,
		Actor: "test", IdempotencyKey: "merge-senders",
	})
	require.NoError(t, err)
	assert.Equal(t, b.VCardUID, run(1)[0].Sender.Value)
	_, err = st.DB().ExecContext(ctx, "UPDATE messages SET is_sent=FALSE WHERE source_message_id='message-1'")
	require.NoError(t, err)
	assert.Equal(t, docbankmedia.AttachmentSender{Kind: "withdrawn"}, run(1)[0].Sender.AttachmentSender)
	run(0)
	_, err = st.DB().ExecContext(ctx, "UPDATE messages SET sender_id=NULL")
	require.NoError(t, err)
	withdrawn := run(1)[0]
	assert.Equal(t, first[1].MessageRef, withdrawn.MessageRef)
	assert.Equal(t, docbankmedia.AttachmentSender{Kind: "withdrawn"}, withdrawn.Sender.AttachmentSender)
	assert.Equal(t, int32(1), r.Uploads.Load())
}

func TestAttachmentMirrorSenderRetryAndContinuation(t *testing.T) {
	ctx := t.Context()
	r := newMirrorRig(t)
	st := r.f.Store
	for range 4 {
		r.add(ctx, "file.pdf", "application/pdf", []byte("shared"))
	}
	id, err := st.EnsureParticipantContext(ctx, "sender@example.org", "", "example.org")
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE messages SET sender_id=?, is_sent=(source_message_id <> 'message-3')`), id)
	require.NoError(t, err)
	require.NoError(t, r.runBatch(ctx))
	r.worker.options.AttachmentSenderConsent = true

	type request struct {
		docbankmedia.SenderOccurrence

		Sender *docbankmedia.AttachmentSender `json:"sender"`
	}
	var mu sync.Mutex
	var writes []request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		data, err := io.ReadAll(req.Body)
		assert.NoError(t, err)
		var body request
		assert.NoError(t, json.Unmarshal(data, &body))
		revision := 0
		if body.Sender != nil {
			writes = append(writes, body)
			if len(writes) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			revision = 1
		}
		_, _ = fmt.Fprintf(w, `{"protocol":"msgvault-sender/v1","message_ref":%q,"content_version_id":%q,"revision":%d}`, body.MessageRef, body.VersionID, revision)
	}))
	t.Cleanup(srv.Close)
	r.worker.client, err = docbankmedia.NewClient(srv.URL, nil)
	require.NoError(t, err)
	require.Error(t, r.runBatch(ctx))
	// The first claim might have reached Docbank. Even with a zero-revision
	// probe, losing sender evidence now requires an explicit withdrawal.
	_, err = st.DB().ExecContext(ctx, "UPDATE messages SET sender_id=NULL WHERE source_message_id='message-1'")
	require.NoError(t, err)
	// Removing the last attachment leaves one gap below the frozen high
	// water mark. Only that unfinished scan should request a continuation.
	_, err = st.DB().ExecContext(ctx, "DELETE FROM attachments WHERE message_id IN (SELECT id FROM messages WHERE source_message_id='message-4')")
	require.NoError(t, err)
	for _, wantMore := range []bool{true, false, false} {
		more, err := r.worker.RunBatch(ctx)
		require.NoError(t, err)
		assert.Equal(t, wantMore, more)
	}
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, writes, 3)
	assert.Equal(t, writes[0].MessageRef, writes[1].MessageRef)
	assert.Equal(t, docbankmedia.AttachmentSender{Kind: "withdrawn"}, *writes[1].Sender)
	assert.NotEqual(t, writes[1].MessageRef, writes[2].MessageRef)
	assert.Equal(t, "email", writes[2].Sender.Kind)
}

func TestAttachmentMirrorSenderNotFound(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"old server", ""}, {"missing upload", `{"code":"not_found"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			r := newMirrorRig(t)
			st := r.f.Store
			r.add(ctx, "file.pdf", "application/pdf", []byte("test"))
			id, err := st.EnsureParticipantContext(ctx, "sender@example.org", "", "example.org")
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE messages SET sender_id=?"), id)
			require.NoError(t, err)
			require.NoError(t, r.runBatch(ctx))
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			r.worker.client, err = docbankmedia.NewClient(srv.URL, nil)
			require.NoError(t, err)
			r.worker.options.AttachmentSenderConsent = true
			err = r.runBatch(ctx)
			if tc.body == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "not_found")
			}
			var attempted int
			require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM docbank_sender_claims").Scan(&attempted))
			assert.Zero(t, attempted)
		})
	}
}
