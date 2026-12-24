package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/attachmentstore"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/packcatalog"
	"go.kenn.io/msgvault/internal/testutil/docbanktest"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestDocbankAttachmentJobReportsUploadFailure(t *testing.T) {
	for _, fault := range []int{0, http.StatusServiceUnavailable} {
		t.Run(strconv.Itoa(fault), func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			f := storetest.New(t)
			t.Setenv(beeperMediaTestKeyEnv, "synthetic-key")
			dir := t.TempDir()
			blobs, err := attachmentstore.New(packcatalog.New(f.Store), dir)
			require.NoError(err)
			t.Cleanup(func() { assert.NoError(blobs.Close()) })
			uploads := docbanktest.NewUploadHandler(t)
			for i := range 2 {
				data := fmt.Appendf(nil, "synthetic document %d", i)
				hash := fmt.Sprintf("%x", sha256.Sum256(data))
				path := filepath.Join(dir, hash[:2], hash)
				require.NoError(os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(os.WriteFile(path, data, 0o600))
				require.NoError(f.Store.UpsertAttachmentRecord(t.Context(), f.CreateMessage(strconv.Itoa(i)), store.AttachmentWrite{ContentHash: hash, StoragePath: hash[:2] + "/" + hash, State: "stored"}))
				if i == 0 && fault != 0 {
					uploads.UploadFaults.Store(hash, fault)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v1/path" {
					_, _ = io.WriteString(w, `{"id":7,"kind":"dir"}`)
					return
				}
				uploads.ServeHTTP(w, r)
			}))
			t.Cleanup(server.Close)
			sched := scheduler.New(nil)
			t.Cleanup(func() { <-sched.Stop().Done() })
			cfg := config.DocbankIntegrationConfig{Enabled: true, AttachmentUploadConsent: true, URL: server.URL, APIKeyEnv: beeperMediaTestKeyEnv}
			require.NoError(configureDocbankAttachmentJob(t.Context(), sched, nil, f.Store, blobs, dir, cfg, nil))
			err = sched.TriggerJob(api.DocbankAttachmentMirrorJob)
			assert.Equal(int32(2), uploads.Uploads.Load(), "one failed upload does not stop the next file")
			if fault != 0 {
				var httpErr *docbankmedia.HTTPError
				require.ErrorAs(err, &httpErr)
				assert.Equal(http.StatusServiceUnavailable, httpErr.Status)
				assert.Equal(err.Error(), sched.JobStatus()[0].LastError)
				uploads.UploadFaults.Clear()
				_, err = f.Store.DB().ExecContext(t.Context(), `UPDATE docbank_attachment_deliveries SET next_action_at=NULL WHERE state='sending'`)
				require.NoError(err)
				require.NoError(sched.TriggerJob(api.DocbankAttachmentMirrorJob))
			} else {
				require.NoError(err)
			}
			assert.Empty(sched.JobStatus()[0].LastError)
			status, err := f.Store.DocbankAttachmentStatus(t.Context(), mustDocbankAttachmentDestination(t, f.Store, cfg))
			require.NoError(err)
			assert.Equal(int64(2), status.Delivered)
		})
	}
}

func mustDocbankAttachmentDestination(t *testing.T, st *store.Store, cfg config.DocbankIntegrationConfig) string {
	t.Helper()
	destination, err := docbankAttachmentDestination(t.Context(), st, cfg)
	require.NoError(t, err)
	return destination.Key()
}

func TestDocbankAttachmentStatusCLI(t *testing.T) {
	for _, tc := range []struct {
		name           string
		args           []string
		method, path   string
		status         int
		response, want string
	}{
		{
			name: "text", args: []string{"attachments", "status"},
			method: http.MethodGet, path: "/api/v1/integrations/docbank/attachments", status: http.StatusOK,
			response: `{"state":"running","upload_consent":true,"folder":"/msgvault","counts":{"delivered":1,"sending":4,"remaining":2,"failed":3,"reasons":{"forbidden":3,"retrying":4}}}`,
			want:     "Folder: /msgvault\nDelivered: 1\nSending: 4\nFiles left to examine: 2\nFailed: 3\nforbidden: 3\nretrying: 4",
		},
		{
			name: "processing", args: []string{"attachments", "status"},
			method: http.MethodGet, path: "/api/v1/integrations/docbank/attachments", status: http.StatusOK,
			response: `{"state":"running","upload_consent":true,"folder":"/msgvault","counts":{"delivered":9,"sending":0,"remaining":0,"failed":0,"reasons":{}},"last_error":"upload unavailable","processing":{"profile":"documents","waiting":3,"requested":1,"extracted":2,"outcomes":{"provider_timeout":1,"unsupported_format":2}}}`,
			want:     "Last error: upload unavailable\nDocument profile: documents\nText extracted: 2\nProcessing: 1\nWaiting: 3\nWithout text (provider_timeout): 1\nWithout text (unsupported_format): 2",
		},
		{
			name: "no_counts", args: []string{"attachments", "status"},
			method: http.MethodGet, path: "/api/v1/integrations/docbank/attachments", status: http.StatusOK,
			response: `{"state":"running","upload_consent":false,"folder":"/msgvault"}`,
			want:     "State: running",
		},
		{
			name: "json", args: []string{"attachments", "status", "--json"},
			method: http.MethodGet, path: "/api/v1/integrations/docbank/attachments", status: http.StatusOK,
			response: `{"state":"running","upload_consent":true,"folder":"/msgvault","counts":{"delivered":1,"sending":4,"remaining":2,"failed":3,"reasons":{"forbidden":3,"retrying":4}},"last_error":"upload failed","processing":{"profile":"documents","waiting":0,"requested":0,"extracted":1,"outcomes":{}}}`,
			want:     `"last_error":"upload failed"`,
		},
		{
			name: "backfill", args: []string{"attachments", "backfill"},
			method: http.MethodPost, path: "/api/v1/integrations/docbank/attachments/backfill", status: http.StatusAccepted,
			response: `{"status":"scheduled"}`,
			want:     "Attachment mirror backfill scheduled.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(tc.method, r.Method)
				assert.Equal(tc.path, r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.response)
			}))
			defer daemon.Close()
			command := newDocbankCmd(func(context.Context) (*daemonclient.Client, func(), error) {
				client, err := daemonclient.New(daemonclient.Config{URL: daemon.URL, AllowInsecure: true})
				return client, func() {
					if client != nil {
						_ = client.Close()
					}
				}, err
			})
			var output bytes.Buffer
			command.SetOut(&output)
			command.SetArgs(tc.args)
			require.NoError(command.ExecuteContext(t.Context()))
			assert.Contains(output.String(), tc.want)
		})
	}
}

func TestDocbankAttachmentConsumerLifecycle(t *testing.T) {
	for _, change := range []string{"consent", "disabled", "folder", "endpoint", "declared move and consent withdrawal", "configuration removed"} {
		t.Run(change, func(t *testing.T) {
			require := require.New(t)
			assert := assert.New(t)
			st := storetest.New(t).Store
			sched := scheduler.New(nil)
			t.Cleanup(func() { <-sched.Stop().Done() })
			cfg := config.DocbankIntegrationConfig{Enabled: true, AttachmentUploadConsent: true, URL: "https://example.com", AttachmentSearchProfile: "existing-profile"}
			require.NoError(configureBeeperMediaJob(t.Context(), sched, nil, st, nil, t.TempDir(), t.TempDir(), cfg, nil))
			assert.True(sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
			recordings, err := newMessageRecordingReader(t.Context(), st, cfg)
			require.NoError(err)
			reader, err := newDocbankAttachmentReader(t.Context(), st, cfg, recordings.Client)
			require.NoError(err)
			require.NotNil(reader)
			if change == "consent" {
				assert.Equal("existing-profile", reader.SearchProfile)
			}
			destination := mustDocbankAttachmentDestination(t, st, cfg)
			key := store.DocbankAttachmentConsumerKey(destination)
			page, err := st.NextDocbankAttachmentPage(t.Context(), destination)
			require.NoError(err)
			require.NoError(st.FinishDocbankAttachmentPage(t.Context(), destination, page))
			require.NoError(configureBeeperMediaJob(t.Context(), sched, nil, st, nil, t.TempDir(), t.TempDir(), cfg, nil))
			_, err = st.GetAttachmentChangeConsumer(t.Context(), key)
			require.NoError(err)
			_, _, err = st.RegisterAttachmentChangeConsumer(t.Context(), store.BeeperMediaAttachmentConsumerKey)
			require.NoError(err)
			consumer, _, err := st.RegisterAttachmentChangeConsumer(t.Context(), "other-feature")
			require.NoError(err)
			require.NoError(st.CompleteAttachmentChangeReconciliation(t.Context(), consumer.ConsumerKey, consumer.BaselineSequence))
			switch change {
			case "consent":
				cfg.AttachmentUploadConsent = false
			case "disabled":
				cfg.Enabled = false
			case "folder":
				cfg.AttachmentFolder = "/other"
			case "endpoint":
				cfg.URL = "https://other.example.com"
			case "declared move and consent withdrawal":
				original := cfg.URL
				cfg.URL = "https://other.example.com"
				cfg.DestinationURL = &original
				cfg.AttachmentUploadConsent = false
				cfg.AllSourcesUploadConsent = true
				cfg.ReferenceConsent = true
			case "configuration removed":
				cfg = config.DocbankIntegrationConfig{}
			}
			gate := api.NewSerialOperationGate()
			err = configureBeeperMediaJob(t.Context(), sched, gate, st, nil, t.TempDir(), t.TempDir(), cfg, nil)
			if change == "endpoint" {
				require.ErrorIs(err, store.ErrDocbankDestinationPaused)
				assert.False(sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
				assert.False(sched.IsJobScheduled(beeperMediaSubmitJob))
				_, err = st.GetAttachmentChangeConsumer(t.Context(), store.BeeperMediaAttachmentConsumerKey)
				require.NoError(err)
				_, err = st.GetAttachmentChangeConsumer(t.Context(), key)
				require.NoError(err)
				return
			}
			require.NoError(err)
			if change == "declared move and consent withdrawal" {
				assert.True(sched.IsJobScheduled(beeperMediaSubmitJob))
				require.NoError(configureRecordingReferenceJob(t.Context(), sched, gate, st, cfg, nil))
				assert.True(sched.IsJobScheduled(recordingReferenceJob))
			}
			if change == "consent" || change == "disabled" || change == "declared move and consent withdrawal" || change == "configuration removed" {
				reader, err = newDocbankAttachmentReader(t.Context(), nil, cfg, nil)
				require.NoError(err)
				assert.False(sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
				assert.Nil(reader)
			} else {
				assert.True(sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
			}
			_, err = st.GetAttachmentChangeConsumer(t.Context(), key)
			require.ErrorIs(err, store.ErrAttachmentChangeConsumerMissing)
			_, err = st.GetAttachmentChangeConsumer(t.Context(), consumer.ConsumerKey)
			assert.NoError(err)
		})
	}
}

func TestDocbankAttachmentGateDrain(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := storetest.New(t).Store
	sched := scheduler.New(nil)
	t.Cleanup(func() { <-sched.Stop().Done() })
	cfg := config.DocbankIntegrationConfig{URL: "https://example.com", AttachmentUploadConsent: true}
	gate := api.NewSerialOperationGate()
	gate.StartDrain()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	err := configureBeeperMediaJob(t.Context(), sched, gate, st, nil, t.TempDir(), t.TempDir(), cfg, logger)
	require.ErrorIs(err, errDocbankDestinationSelection)
	assert.Contains(err.Error(), docbankAttachmentGateLabel)
	assert.Equal(1, strings.Count(logs.String(), "Docbank attachment mirror unavailable"))
	assert.Contains(logs.String(), "operation gate unavailable for "+docbankAttachmentGateLabel)
}

func TestDocbankAttachmentAddressChangePreservesConsumer(t *testing.T) {
	st := storetest.New(t).Store
	sched := scheduler.New(nil)
	t.Cleanup(func() { <-sched.Stop().Done() })
	cfg := config.DocbankIntegrationConfig{Enabled: true, AttachmentUploadConsent: true, URL: "https://old.example.com"}
	require.NoError(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil))
	destination := mustDocbankAttachmentDestination(t, st, cfg)
	_, err := st.NextDocbankAttachmentPage(t.Context(), destination)
	require.NoError(t, err)
	before, err := st.GetAttachmentChangeConsumer(t.Context(), store.DocbankAttachmentConsumerKey(destination))
	require.NoError(t, err)
	cfg.URL = "https://new.example.com"
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	err = configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, logger)
	require.Error(t, err)
	assert.Contains(t, logs.String(), "restore the prior address")
	assert.Contains(t, logs.String(), "original address for the same vault")
	assert.Contains(t, logs.String(), "disable Docbank at the prior address")
	assert.NotContains(t, logs.String(), cfg.URL)
	assert.False(t, sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
	afterPause, err := st.GetAttachmentChangeConsumer(t.Context(), store.DocbankAttachmentConsumerKey(destination))
	require.NoError(t, err)
	require.Equal(t, before, afterPause)
	cfg.Enabled = false
	require.ErrorIs(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil), store.ErrDocbankDestinationPaused)
	_, err = st.GetAttachmentChangeConsumer(t.Context(), store.DocbankAttachmentConsumerKey(destination))
	require.NoError(t, err)
	cfg.Enabled = true
	old := "https://old.example.com"
	cfg.DestinationURL = &old
	require.NoError(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil))
	assert.True(t, sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
	got := mustDocbankAttachmentDestination(t, st, cfg)
	assert.Equal(t, destination, got)
	after, err := st.GetAttachmentChangeConsumer(t.Context(), store.DocbankAttachmentConsumerKey(destination))
	require.NoError(t, err)
	assert.Equal(t, before, after)
	wrong := "https://wrong.example.com"
	cfg.DestinationURL = &wrong
	require.Error(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil))
	_, err = st.GetAttachmentChangeConsumer(t.Context(), store.DocbankAttachmentConsumerKey(destination))
	require.NoError(t, err)
	cfg.URL = "https://new.example.com"
	cfg.DestinationURL = &cfg.URL
	require.ErrorIs(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil), store.ErrDocbankDestinationPaused)
	// Disabling at the remembered live endpoint retires the old identity after a move.
	cfg.Enabled = false
	cfg.DestinationURL = nil
	require.NoError(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil))
	_, err = st.GetAttachmentChangeConsumer(t.Context(), store.DocbankAttachmentConsumerKey(destination))
	require.ErrorIs(t, err, store.ErrAttachmentChangeConsumerMissing)
	cfg.URL = "https://different.example.com"
	cfg.Enabled = true
	require.NoError(t, configureDocbankAttachmentJob(t.Context(), sched, nil, st, nil, t.TempDir(), cfg, nil))
}

type rejectMirrorSelectionGate struct{ *api.SerialOperationGate }

func (g *rejectMirrorSelectionGate) BeginLabeledWorkContext(ctx context.Context, label string) (func(), bool) {
	if label == docbankAttachmentGateLabel {
		return nil, false
	}
	return g.SerialOperationGate.BeginLabeledWorkContext(ctx, label)
}

func TestDocbankSelectionFailureStopsMedia(t *testing.T) {
	st := storetest.New(t).Store
	sched := scheduler.New(nil)
	t.Cleanup(func() { <-sched.Stop().Done() })
	_, _, err := st.RegisterAttachmentChangeConsumer(t.Context(), store.BeeperMediaAttachmentConsumerKey)
	require.NoError(t, err)
	gate := &rejectMirrorSelectionGate{api.NewSerialOperationGate()}
	cfg := config.DocbankIntegrationConfig{Enabled: true, AttachmentUploadConsent: true, URL: "https://example.test"}
	err = configureBeeperMediaJob(t.Context(), sched, gate, st, nil, t.TempDir(), t.TempDir(), cfg, nil)
	require.ErrorIs(t, err, errDocbankDestinationSelection)
	assert.False(t, sched.IsJobScheduled(beeperMediaSubmitJob))
	_, err = st.GetAttachmentChangeConsumer(t.Context(), store.BeeperMediaAttachmentConsumerKey)
	assert.NoError(t, err)
}

func TestDocbankInvalidReplacementPreservesProgress(t *testing.T) {
	ctx := t.Context()
	st := storetest.New(t).Store
	sched := scheduler.New(nil)
	t.Cleanup(func() { <-sched.Stop().Done() })
	old := "http://127.0.0.1:8487"
	cfg := config.DocbankIntegrationConfig{Enabled: true, AttachmentUploadConsent: true, URL: old}
	configure := func() error {
		return configureBeeperMediaJob(ctx, sched, nil, st, nil, t.TempDir(), t.TempDir(), cfg, nil)
	}
	require.NoError(t, configure())
	dest := mustDocbankAttachmentDestination(t, st, cfg)
	_, err := st.NextDocbankAttachmentPage(ctx, dest)
	require.NoError(t, err)
	hash := strings.Repeat("a", 64)
	require.NoError(t, st.RecordDocbankAttachment(ctx, dest, store.DocbankAttachmentDelivery{ContentHash: hash},
		store.DocbankAttachmentRef{Endpoint: old, Folder: cfg.MirrorFolder(), NodeID: 8, VersionID: "v1"}, ""))
	receipts := func() []store.DocbankAttachmentRef {
		refs, err := store.LoadDocbankAttachmentRefs(ctx, st.DB(), st.Rebind, "", []string{hash})
		require.NoError(t, err)
		return refs[hash]
	}
	require.Len(t, receipts(), 1)
	media, _, err := st.RegisterAttachmentChangeConsumer(ctx, store.BeeperMediaAttachmentConsumerKey)
	require.NoError(t, err)
	require.NoError(t, st.CompleteAttachmentChangeReconciliation(ctx, media.ConsumerKey, media.BaselineSequence))
	checkpoint := func(key string) store.AttachmentChangeConsumer {
		consumer, err := st.GetAttachmentChangeConsumer(ctx, key)
		assert.NoError(t, err)
		return consumer
	}
	media = checkpoint(media.ConsumerKey)
	mirror := checkpoint(store.DocbankAttachmentConsumerKey(dest))
	checkProgress := func() {
		assert.Equal(t, media, checkpoint(media.ConsumerKey))
		assert.Equal(t, mirror, checkpoint(mirror.ConsumerKey))
	}

	cfg.URL, cfg.DestinationURL = "http://docbank:8485", &old
	require.ErrorIs(t, configure(), errDocbankDestinationSelection)
	assert.False(t, sched.IsJobScheduled(api.DocbankAttachmentMirrorJob))
	assert.False(t, sched.IsJobScheduled(beeperMediaSubmitJob))
	assert.Empty(t, receipts())
	checkProgress()

	cfg.TrustPrivateNetwork = true
	require.NoError(t, configure())
	checkProgress()
	require.Len(t, receipts(), 1)
	assert.Equal(t, cfg.URL, receipts()[0].Endpoint)
}
