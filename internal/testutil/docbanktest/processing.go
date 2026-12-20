package docbanktest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
)

type ProcessingSelector struct {
	NodeID           int64  `json:"node_id"`
	ContentVersionID string `json:"content_version_id"`
	Profile          string `json:"profile"`
}

type FlowHop struct {
	Capability   string   `json:"capability"`
	InputClasses []string `json:"input_classes"`
}

// ProcessingHandler models Docbank's profile, plan, job stream, and status routes.
// Configure fields between worker passes; request records are guarded by Mu.
type ProcessingHandler struct {
	folderJobs        map[ProcessingSelector]map[string]string
	Builds            int
	Profile           string
	Selector          *ProcessingSelector
	ConsentState      string
	Flow              []FlowHop
	Bindings          []string
	EmbeddingJobIDs   []string
	CompletedBindings int
	JobFaults         map[string]int
	PollFaults        map[string]int
	Reasons           map[string]string
	IneligibleReasons map[string]string
	Rendition         bool
	T                 *testing.T
	Mu                sync.Mutex
	Fingerprint       string
	PlanFingerprint   string
	Faults            map[string]int       // content version to plan HTTP status
	States            map[string][3]string // job ID to state, phase, and failure code
	Polls             []string
	Plans             []string
	Jobs              []string
}

func ProcessingJobID(version, fingerprint string) string {
	sum := sha256.Sum256([]byte("job:" + version + ":" + fingerprint))
	return hex.EncodeToString(sum[:])
}

func NewProcessingHandler(t *testing.T) *ProcessingHandler {
	t.Helper()
	return &ProcessingHandler{Profile: "documents", JobFaults: map[string]int{}, PollFaults: map[string]int{}, Reasons: map[string]string{}, T: t, Fingerprint: strings.Repeat("a", 64), Rendition: true, PlanFingerprint: strings.Repeat("b", 64), Faults: map[string]int{}, States: map[string][3]string{}}
}

// SeedFolderJob registers a build from a different caller with its own job ID.
func (h *ProcessingHandler) SeedFolderJob(sel ProcessingSelector, fp, id string) {
	h.folderJobs = map[ProcessingSelector]map[string]string{sel: {fp: id}}
	h.States[id] = [3]string{"running", "rendition", ""}
	h.Builds++
}

func (h *ProcessingHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.Mu.Lock()
	defer h.Mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/api/v1/processing/profiles":
		assert.Equal(h.T, http.MethodGet, r.Method)
		assert.NoError(h.T, json.MarshalWrite(w, []map[string]any{{"name": h.Profile, "embedding_bindings": h.Bindings, "query_embedding_bindings": h.Bindings, "fingerprint": h.Fingerprint, "rendition": h.Rendition}}))
	case "/api/v1/processing/plans", "/api/v1/processing/jobs":
		assert.Equal(h.T, http.MethodPost, r.Method)
		var input struct {
			Selector    ProcessingSelector `json:"selector"`
			Fingerprint string             `json:"plan_fingerprint"`
			Consent     *bool              `json:"consent"`
		}
		if !assert.NoError(h.T, json.UnmarshalRead(r.Body, &input)) {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		assert.Positive(h.T, input.Selector.NodeID)
		assert.Equal(h.T, h.Profile, input.Selector.Profile)
		if h.Selector != nil {
			assert.Equal(h.T, *h.Selector, input.Selector)
		}
		version := input.Selector.ContentVersionID
		if r.URL.Path == "/api/v1/processing/plans" {
			h.Plans = append(h.Plans, version)
			if status := h.Faults[version]; status != 0 {
				w.WriteHeader(status)
				assert.NoError(h.T, json.MarshalWrite(w, map[string]string{"code": h.Reasons[version]}))
				return
			}
			assert.NoError(h.T, json.MarshalWrite(w, map[string]any{"selector": input.Selector, "profile_fingerprint": h.Fingerprint, "fingerprint": h.PlanFingerprint, "flow": h.Flow, "consent_state": h.ConsentState, "rendition_ineligible_reason": h.IneligibleReasons[version]}))
		} else {
			assert.Equal(h.T, h.PlanFingerprint, input.Fingerprint)
			if assert.NotNil(h.T, input.Consent) {
				assert.False(h.T, *input.Consent)
			}
			h.Jobs = append(h.Jobs, version)
			if status := h.JobFaults[version]; status != 0 {
				w.WriteHeader(status)
				assert.NoError(h.T, json.MarshalWrite(w, map[string]string{"code": h.Reasons[version]}))
				return
			}
			id := h.folderJobs[input.Selector][h.Fingerprint]
			if id == "" {
				id = ProcessingJobID(version, h.Fingerprint)
			}
			state, ok := h.States[id]
			if ok && state[0] == "operator_required" {
				w.WriteHeader(http.StatusConflict)
				assert.NoError(h.T, json.MarshalWrite(w, map[string]string{"code": "rendition_operator_required"}))
				return
			}
			if ok && state[0] == "failed" && state[2] != "consent" && state[2] != "stale_authority" && state[2] != "pdf_password_required" {
				w.WriteHeader(http.StatusUnprocessableEntity)
				assert.NoError(h.T, json.MarshalWrite(w, map[string]string{"code": "rendition_failed"}))
				return
			}
			if !ok || state[0] == "failed" {
				h.Builds++
				h.States[id] = [3]string{"queued", "rendition", ""}
			}
			assert.NoError(h.T, json.MarshalWrite(w, map[string]any{"type": "job", "job": map[string]string{"id": id}}))
		}
	default:
		if id, ok := strings.CutPrefix(r.URL.Path, "/api/v1/processing/jobs/"); ok {
			assert.Equal(h.T, http.MethodGet, r.Method)
			h.Polls = append(h.Polls, id)
			if status := h.PollFaults[id]; status != 0 {
				w.WriteHeader(status)
				return
			}
			state, ok := h.States[id]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				assert.NoError(h.T, json.MarshalWrite(w, map[string]string{"code": "not_found"}))
				return
			}
			assert.NoError(h.T, json.MarshalWrite(w, map[string]any{"job_id": id, "state": state[0], "phase": state[1], "failure_code": state[2], "embedding_job_ids": h.EmbeddingJobIDs, "completed_bindings": h.CompletedBindings}))
		} else {
			http.Error(w, "unexpected processing route "+r.URL.Path, http.StatusNotFound)
		}
	}
}

// WriteJobStatus writes the shared Docbank processing job response.
func WriteJobStatus(w http.ResponseWriter, id, state, phase, code string) {
	if err := json.MarshalWrite(w, map[string]any{"job_id": id, "state": state, "phase": phase,
		"failure_code": code, "embedding_job_ids": []string{}, "completed_bindings": 0}); err != nil {
		http.Error(w, "encode job status", http.StatusInternalServerError)
	}
}
