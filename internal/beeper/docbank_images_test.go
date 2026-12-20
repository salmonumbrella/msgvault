package beeper

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func TestAttachmentMirrorImageCatchup(t *testing.T) {
	ctx := t.Context()
	r := newMirrorRig(t)
	st := r.f.Store
	shot := image.NewRGBA(image.Rect(0, 0, 240, 24))
	draw.Draw(shot, shot.Bounds(), image.White, image.Point{}, draw.Src)
	pen := font.Drawer{Dst: shot, Src: image.Black, Face: basicfont.Face7x13, Dot: fixed.P(4, 16)}
	pen.DrawString("orchid ferry at noon")
	var data bytes.Buffer
	require.NoError(t, png.Encode(&data, shot))
	for i := range 20 {
		addStoredMediaSource(ctx, t, &mediaWorld{st: st, dir: r.dir}, "gmail", fmt.Sprintf("chat-%d@example.com", i%2), fmt.Sprintf("msg-%d", i), data.Bytes(), "screen.png", "image/png", "", store.AttachmentRoleStandalone, "stored", nil, "part", "part")
	}
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, r.status().Delivered)
	counts := func() store.DocbankImageSummary {
		c, err := st.DocbankImageCounts(ctx, "dest", r.worker.options.ImageProfile)
		require.NoError(t, err)
		return c
	}
	assert.EqualValues(t, 1, counts().Reasons["image_profile_off"])
	assert.Empty(t, r.processing.Plans)
	assert.Empty(t, r.processing.Jobs)
	r.worker.options.ImageProfile = "ocr"
	files, err := st.DocbankImages(ctx, "dest", "ocr", "fp", "", 20, false)
	require.NoError(t, err)
	require.Len(t, files, 1)
	file := files[0]
	sel := docbankmedia.ProcessingSelector{NodeID: file.NodeID, ContentVersionID: file.VersionID, Profile: "ocr"}
	var starts, polls atomic.Int32
	var grant atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		write := func(v any) { assert.NoError(t, json.MarshalWrite(w, v)) }
		switch req.URL.Path {
		case "/api/v1/processing/profiles":
			write([]map[string]any{{"name": "ocr", "fingerprint": "fp", "rendition": true, "embedding_bindings": []string{"text"}, "query_embedding_bindings": []string{"text"}}})
		case "/api/v1/processing/plans":
			state := "revoked"
			if grant.Load() {
				state = "active"
			}
			write(docbankmedia.ProcessingPlan{Fingerprint: "plan", ProfileFingerprint: "fp", Selector: sel, ConsentState: state, Flow: []docbankmedia.ProcessingFlowHop{{Capability: "rendition"}, {Capability: "embedding", InputClasses: []string{"rendition_chunk"}}, {Capability: "query_embedding", InputClasses: []string{"query_text"}}}})
		case "/api/v1/processing/jobs":
			var body struct {
				Consent  *bool                           `json:"consent"`
				Plan     string                          `json:"plan_fingerprint"`
				Selector docbankmedia.ProcessingSelector `json:"selector"`
			}
			assert.NoError(t, json.UnmarshalRead(req.Body, &body))
			assert.Equal(t, sel, body.Selector)
			assert.Equal(t, "plan", body.Plan)
			if assert.NotNil(t, body.Consent) {
				assert.False(t, *body.Consent)
			}
			starts.Add(1)
			write(map[string]any{"type": "job", "job": map[string]string{"id": "shared"}})
		case "/api/v1/processing/jobs/shared":
			job := docbankmedia.JobStatus{JobID: "shared", Phase: "embedding", State: "completed"}
			switch polls.Add(1) {
			case 1:
				job.State = "partial"
			case 2:
			default:
				job.EmbeddingJobIDs = []string{"binding"}
				job.CompletedBindings = 1
			}
			write(job)
		case "/api/v1/versions/" + file.VersionID:
			write(map[string]any{"id": file.VersionID, "node_id": file.NodeID, "blob_hash": file.ContentHash})
		case fmt.Sprintf("/api/v1/nodes/%d", file.NodeID):
			write(map[string]any{"id": file.NodeID, "revision": 1, "current_version_id": file.VersionID})
		case "/api/v1/renditions/text":
			write(map[string]any{"source": map[string]any{"node_id": file.NodeID, "revision": 1, "version_id": file.VersionID, "blob_hash": file.ContentHash}, "state": "ready", "profile": map[string]string{"name": "ocr", "fingerprint": "fp"}, "attachment_id": "attachment", "build_id": "build", "artifact": map[string]string{"sha256": strings.Repeat("a", 64)}})
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			http.NotFound(w, req)
		}
	}))
	defer srv.Close()
	r.worker.client, err = docbankmedia.NewClient(srv.URL, nil)
	require.NoError(t, err)
	apply := func() {
		require.NoError(t, st.EnrollDocbankImages(ctx, "dest", "ocr", "fp", files))
		require.NoError(t, r.runBatch(ctx))
	}
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().Historical)
	apply()
	assert.EqualValues(t, 1, counts().Reasons["consent_revoked"])
	assert.Zero(t, starts.Load())
	grant.Store(true)
	apply()
	apply()
	for i := range 3 {
		r.processingDue()
		require.NoError(t, r.runBatch(ctx))
		c := counts()
		assert.EqualValues(t, 1, c.Extracted)
		if i < 2 {
			assert.EqualValues(t, 1, c.Pending)
			assert.Zero(t, c.Embedded)
		}
	}
	apply()
	assert.EqualValues(t, 1, counts().Embedded)
	assert.EqualValues(t, 1, starts.Load())
	assert.EqualValues(t, 3, polls.Load())
}

func TestAttachmentMirrorImagePublication(t *testing.T) {
	now := time.Now()
	for _, state := range []string{"completed", "partial"} {
		d := store.DocbankAttachmentProcessing{TextState: "ready"}
		job := docbankmedia.JobStatus{State: state}
		assert.Equal(t, store.BeeperMediaPollDelay, imagePublication(&d, job, 2, now).delay)
		resumed := store.DocbankAttachmentProcessing{TextState: d.TextState, RecheckUntil: d.RecheckUntil}
		assert.Equal(t, "failed:embedding_unresolved", imagePublication(&resumed, job, 2, now.Add(store.BeeperMediaRetryDelay)).outcome)
		assert.Equal(t, "ready", resumed.TextState)
		job.FailureCode = "provider_timeout"
		assert.Equal(t, "failed:provider_timeout", imagePublication(&d, job, 2, now).outcome)
	}
	d := store.DocbankAttachmentProcessing{TextState: "verified_empty"}
	assert.Equal(t, "completed", imagePublication(&d, docbankmedia.JobStatus{State: "completed"}, 0, now).outcome)
	assert.Equal(t, "unconfigured", d.EmbeddingState)
}
