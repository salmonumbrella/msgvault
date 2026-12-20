package beeper

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"image"
	"image/draw"
	"image/png"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/docbanktest"
	"golang.org/x/image/font"
	"golang.org/x/image/font/basicfont"
	"golang.org/x/image/math/fixed"
)

func TestAttachmentMirrorImageFirstPlanRetry(t *testing.T) {
	ctx := t.Context()
	r := newMirrorRig(t)
	h := r.processing
	h.Profile, h.ConsentState = "ocr", "active"
	h.Flow = []docbanktest.FlowHop{{Capability: "rendition"}}
	r.worker.options.ImageProfile = h.Profile
	hash := r.add(ctx, "screenshot.png", "image/png", []byte("image fixture"))
	require.NoError(t, r.f.Store.RecordDocbankAttachment(ctx, "dest", store.DocbankAttachmentDelivery{ContentHash: hash, MIMEType: "image/png", ImageProfile: h.Profile}, store.DocbankAttachmentRef{NodeID: 7, VersionID: "shot"}, ""))
	h.Faults["shot"] = http.StatusServiceUnavailable
	require.Error(t, r.runBatch(ctx))
	counts, err := r.f.Store.DocbankImageCounts(ctx, "dest", h.Profile)
	require.NoError(t, err)
	assert.EqualValues(t, 1, counts.Queued)
	assert.Zero(t, counts.Historical)
	assert.Empty(t, h.Jobs)
	delete(h.Faults, "shot")
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.Equal(t, []string{"shot", "shot"}, h.Plans)
	assert.Equal(t, []string{"shot"}, h.Jobs)
}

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
	sel := docbanktest.ProcessingSelector{NodeID: file.NodeID, ContentVersionID: file.VersionID, Profile: "ocr"}
	h := r.processing
	h.Profile, h.Selector, h.Fingerprint, h.ConsentState = "ocr", &sel, "fp", "revoked"
	h.Bindings = []string{"text"}
	h.Flow = []docbanktest.FlowHop{{Capability: "rendition"}, {Capability: "embedding", InputClasses: []string{"rendition_chunk"}}, {Capability: "query_embedding", InputClasses: []string{"query_text"}}}
	evidenceState := "ready"
	evidenceOutage := false
	r.evidence = func(w http.ResponseWriter, req *http.Request) {
		write := func(v any) { assert.NoError(t, json.MarshalWrite(w, v)) }
		switch req.URL.Path {
		case "/api/v1/versions/" + file.VersionID:
			write(map[string]any{"id": file.VersionID, "node_id": file.NodeID, "blob_hash": file.ContentHash})
		case fmt.Sprintf("/api/v1/nodes/%d", file.NodeID):
			write(map[string]any{"id": file.NodeID, "revision": 1, "current_version_id": file.VersionID})
		case "/api/v1/renditions/text":
			if evidenceOutage {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			write(map[string]any{"source": map[string]any{"node_id": file.NodeID, "revision": 1, "version_id": file.VersionID, "blob_hash": file.ContentHash}, "state": evidenceState, "profile": map[string]string{"name": "ocr", "fingerprint": h.Fingerprint}, "attachment_id": "attachment", "build_id": "build", "artifact": map[string]string{"sha256": strings.Repeat("a", 64)}})
		default:
			t.Errorf("unexpected %s", req.URL.Path)
			http.NotFound(w, req)
		}
	}
	apply := func() {
		require.NoError(t, st.EnrollDocbankImages(ctx, "dest", "ocr", h.Fingerprint, files))
		require.NoError(t, r.runBatch(ctx))
	}
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().Historical)
	apply()
	assert.EqualValues(t, 1, counts().Reasons["consent_revoked"])
	assert.Empty(t, h.Jobs)
	h.ConsentState = "active"
	id := strings.Repeat("f", 64)
	h.SeedFolderJob(sel, h.Fingerprint, id)
	apply()
	apply()
	for i, state := range []string{"partial", "completed", "completed"} {
		h.States[id] = [3]string{state, "embedding", ""}
		if i == 2 {
			h.EmbeddingJobIDs = []string{"binding"}
			h.CompletedBindings = 1
		}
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
	assert.Equal(t, []string{file.VersionID}, h.Jobs)
	assert.Equal(t, []string{id, id, id}, h.Polls)
	assert.Equal(t, 1, h.Builds)
	// An embedding failure on the next profile preserves the verified rendition.
	h.Fingerprint = "changed"
	id = docbanktest.ProcessingJobID(file.VersionID, h.Fingerprint)
	apply()
	h.States[id] = [3]string{"failed", "embedding", "provider_timeout"}
	h.CompletedBindings = 0
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().EmbeddingFailed)
	assert.EqualValues(t, 1, counts().Extracted)
	assert.EqualValues(t, 1, counts().Reasons["provider_timeout"])
	// The replacement job may publish a different rendition after a restore.
	evidenceState = "verified_empty"
	h.States[id] = [3]string{"completed", "embedding", ""}
	h.CompletedBindings = 1
	require.NoError(t, st.EnrollDocbankImages(ctx, "dest", "ocr", h.Fingerprint, files))
	require.NoError(t, r.runBatch(ctx))
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().Embedded)
	assert.Zero(t, counts().EmbeddingFailed)
	assert.EqualValues(t, 1, counts().VerifiedEmpty)
	assert.Zero(t, counts().Extracted)
	evidenceState = "ready"

	// A backup restore loses a published rendition before embedding completes.
	h.Fingerprint = "restored"
	id = docbanktest.ProcessingJobID(file.VersionID, h.Fingerprint)
	apply()
	h.States[id] = [3]string{"running", "embedding", ""}
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().Extracted)
	assert.EqualValues(t, 1, counts().Pending)
	delete(h.States, id)
	h.ConsentState = "revoked"
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	c := counts()
	assert.EqualValues(t, 1, c.Blocked)
	assert.Zero(t, c.Published)
	assert.Zero(t, c.Extracted)
	assert.Zero(t, c.Pending)

	h.ConsentState = "active"
	evidenceState = "verified_empty"
	h.States[id] = [3]string{"completed", "embedding", ""}
	apply()
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().VerifiedEmpty)
	assert.Zero(t, counts().Extracted)

	h.Fingerprint = "unavailable"
	evidenceOutage = true
	evidenceState = "ready"
	apply()
	id = docbanktest.ProcessingJobID(file.VersionID, h.Fingerprint)
	h.States[id] = [3]string{"completed", "embedding", ""}
	starts := len(h.Jobs)
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().Queued)
	assert.Zero(t, counts().Failed)
	assert.EqualValues(t, 1, counts().Unavailable)
	assert.Zero(t, counts().Published)
	evidenceOutage = false
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	assert.Len(t, h.Jobs, starts)
	assert.EqualValues(t, 1, counts().Extracted)

	// A terminal poll refusal stops the worker, unlike a temporary outage.
	h.Fingerprint = "poll"
	evidenceState = "ready"
	apply()
	id = docbanktest.ProcessingJobID(file.VersionID, h.Fingerprint)
	h.States[id] = [3]string{"running", "embedding", ""}
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	h.PollFaults[id] = http.StatusServiceUnavailable
	r.processingDue()
	require.Error(t, r.runBatch(ctx))
	assert.EqualValues(t, 1, counts().Pending)
	h.PollFaults[id] = http.StatusForbidden
	r.processingDue()
	require.NoError(t, r.runBatch(ctx))
	c = counts()
	assert.EqualValues(t, 1, c.Blocked)
	assert.EqualValues(t, 1, c.Extracted)
	assert.EqualValues(t, 1, c.Unresolved)
	assert.Zero(t, c.Pending)
}

func TestAttachmentMirrorImageProfileDrift(t *testing.T) {
	ctx := t.Context()
	r := newMirrorRig(t)
	st, h := r.f.Store, r.processing
	h.Profile, h.ConsentState, h.Fingerprint = "ocr", "active", "A"
	h.Flow = []docbanktest.FlowHop{{Capability: "rendition"}}
	r.worker.options.ImageProfile = h.Profile
	for _, version := range []string{"queued", "skipped", "pdf"} {
		mime := "image/png"
		if version == "pdf" {
			mime = "application/pdf"
		}
		hash := r.add(ctx, version, mime, []byte(version))
		require.NoError(t, st.RecordDocbankAttachment(ctx, "dest", store.DocbankAttachmentDelivery{ContentHash: hash, MIMEType: mime}, store.DocbankAttachmentRef{NodeID: 7, VersionID: version}, ""))
	}
	files, err := st.DocbankImages(ctx, "dest", "ocr", "A", "", 20, false)
	require.NoError(t, err)
	require.Len(t, files, 2)
	files[1].Outcome = "skipped:unsupported"
	require.NoError(t, st.EnrollDocbankImages(ctx, "dest", "ocr", "A", files))
	h.Fingerprint = "B"
	require.NoError(t, r.runBatch(ctx))
	assert.Empty(t, h.Plans)
	assert.Empty(t, h.Jobs)
	counts, err := st.DocbankImageCounts(ctx, "dest", "ocr")
	require.NoError(t, err)
	assert.EqualValues(t, 2, counts.Delivered)
	assert.EqualValues(t, 2, counts.Historical)
	assert.EqualValues(t, 2, counts.Reasons["profile_changed"])
	assert.Zero(t, counts.Queued)
	fresh, err := st.DocbankImages(ctx, "dest", "ocr", "B", "", 20, false)
	require.NoError(t, err)
	require.Len(t, fresh, 2)
	for i := range fresh {
		fresh[i].Outcome = ""
	}
	require.NoError(t, st.EnrollDocbankImages(ctx, "dest", "ocr", "B", fresh))
	visible, err := st.DocbankImageVisible(ctx, "dest", "ocr", files[0])
	require.NoError(t, err)
	assert.False(t, visible)
	require.NoError(t, st.RecordDocbankImage(ctx, "dest", "ocr", files[0], time.Time{}))
	require.NoError(t, r.runBatch(ctx))
	assert.ElementsMatch(t, []string{"queued", "skipped"}, h.Jobs)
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
