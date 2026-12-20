package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
)

// DocbankAttachmentStatus reports mirror outcomes and scan progress.
type DocbankAttachmentStatus struct {
	Images        *store.DocbankImageSummary                `json:"images,omitempty"`
	State         string                                    `json:"state" enum:"running,docbank_disabled,consent_off,worker_unavailable"`
	UploadConsent bool                                      `json:"upload_consent"`
	Folder        string                                    `json:"folder"`
	LastError     string                                    `json:"last_error,omitempty"`
	Processing    *store.DocbankAttachmentProcessingSummary `json:"processing,omitempty"`
	Counts        *store.DocbankAttachmentSummary           `json:"counts,omitempty"`
}

type DocbankAttachmentBackfillResponse struct {
	Status string `json:"status"`
}

const DocbankAttachmentMirrorJob = "docbank-attachment-mirror"

type DocbankAttachmentReader struct {
	Client            *docbankmedia.Client
	Store             *store.Store
	Destination       string
	Folder            string
	SearchProfile     string
	maxSearchVersions int
}

func (s *Server) registerDocbankAttachmentRoutes(api huma.API) {
	s.registerImageBackfill(api)
	statusOp := rawAPIV1Operation("getDocbankAttachmentStatus", http.MethodGet,
		"/integrations/docbank/attachments", "Read attachment mirror status")
	statusOp.Errors = append(statusOp.Errors, http.StatusServiceUnavailable)
	huma.Register(api, statusOp, func(ctx context.Context, _ *struct{}) (*struct{ Body DocbankAttachmentStatus }, error) {
		reader := s.docbankAttachments
		if s.cfg != nil && (!s.cfg.Integrations.Docbank.Enabled || !s.cfg.Integrations.Docbank.AttachmentUploadConsent) {
			state := "consent_off"
			if !s.cfg.Integrations.Docbank.Enabled {
				state = "docbank_disabled"
			}
			return &struct{ Body DocbankAttachmentStatus }{Body: DocbankAttachmentStatus{State: state, UploadConsent: s.cfg.Integrations.Docbank.AttachmentUploadConsent, Folder: s.cfg.Integrations.Docbank.MirrorFolder()}}, nil
		}
		if reader == nil || reader.Store == nil {
			return nil, huma.Error503ServiceUnavailable("attachment mirror store unavailable")
		}
		if s.scheduler == nil || !s.scheduler.IsJobScheduled(DocbankAttachmentMirrorJob) {
			// Consent stands, but nothing is being mirrored until the worker starts.
			return &struct{ Body DocbankAttachmentStatus }{Body: DocbankAttachmentStatus{State: "worker_unavailable", UploadConsent: true, Folder: reader.Folder}}, nil
		}
		counts, err := reader.Store.DocbankAttachmentStatus(ctx, reader.Destination)
		if err != nil {
			return nil, huma.Error500InternalServerError("read attachment mirror status")
		}
		result := DocbankAttachmentStatus{State: "running", UploadConsent: true, Folder: reader.Folder, Counts: &counts}
		var imageProfile string
		if s.cfg != nil {
			imageProfile = s.cfg.Integrations.Docbank.ImageProfile
		}
		images, err := reader.Store.DocbankImageCounts(ctx, reader.Destination, imageProfile)
		if err != nil {
			return nil, huma.Error500InternalServerError("read image processing status")
		}
		result.Images = &images
		if imageProfile != "" || s.cfg != nil && s.cfg.Integrations.Docbank.DocumentProfile != "" {
			for _, job := range s.scheduler.JobStatus() {
				if job.Name == DocbankAttachmentMirrorJob {
					result.LastError = job.LastError
					break
				}
			}
		}
		if s.cfg != nil && s.cfg.Integrations.Docbank.DocumentProfile != "" {
			processing, err := reader.Store.DocbankAttachmentProcessingCounts(ctx, reader.Destination, s.cfg.Integrations.Docbank.DocumentProfile)
			if err != nil {
				return nil, huma.Error500InternalServerError("read attachment processing status")
			}
			processing.Profile = s.cfg.Integrations.Docbank.DocumentProfile
			result.Processing = &processing
		}
		return &struct{ Body DocbankAttachmentStatus }{Body: result}, nil
	})
	backfillOp := rawAPIV1Operation("backfillDocbankAttachments", http.MethodPost,
		"/integrations/docbank/attachments/backfill", "Retry failures and restart attachment mirror discovery")
	backfillOp.DefaultStatus = http.StatusAccepted
	backfillOp.Errors = append(backfillOp.Errors, http.StatusConflict, http.StatusServiceUnavailable)
	huma.Register(api, backfillOp, func(ctx context.Context, _ *struct{}) (*struct {
		Body DocbankAttachmentBackfillResponse
	}, error) {
		if s.cfg != nil && (!s.cfg.Integrations.Docbank.Enabled || !s.cfg.Integrations.Docbank.AttachmentUploadConsent) {
			return nil, huma.Error409Conflict("enable the Docbank integration and attachment_upload_consent first")
		}
		if s.docbankAttachments == nil {
			return nil, huma.Error503ServiceUnavailable("attachment mirror store unavailable")
		}
		if s.scheduler == nil || !s.scheduler.IsJobScheduled(DocbankAttachmentMirrorJob) {
			return nil, huma.Error503ServiceUnavailable("attachment mirror scheduler unavailable")
		}
		reader := s.docbankAttachments
		if reader.Store == nil {
			return nil, huma.Error503ServiceUnavailable("attachment mirror store unavailable")
		}
		if err := reader.Store.RetryDocbankAttachments(ctx, reader.Destination); err != nil {
			return nil, huma.Error500InternalServerError("restart attachment mirror")
		}
		if _, err := s.scheduler.StartJob(DocbankAttachmentMirrorJob, false); err != nil {
			return nil, huma.Error503ServiceUnavailable("start attachment mirror job")
		}
		return &struct {
			Body DocbankAttachmentBackfillResponse
		}{Body: DocbankAttachmentBackfillResponse{Status: "scheduled"}}, nil
	})
}

type DocbankImageBackfill struct {
	PreviewToken string `json:"preview_token,omitempty"`
	Apply        bool   `json:"apply"`
	After        string `json:"after" pattern:"^([a-f0-9]{64})?$"`
	Limit        int    `json:"limit" minimum:"1" maximum:"100" default:"20"`
}

type DocbankImagePreview struct {
	Outcome        string                          `json:"outcome"`
	TextState      string                          `json:"text_state"`
	EmbeddingState string                          `json:"embedding_state"`
	Name           string                          `json:"name"`
	ContentHash    string                          `json:"content_hash"`
	Selector       docbankmedia.ProcessingSelector `json:"selector"`
	Plan           docbankmedia.ProcessingPlan     `json:"plan"`
	Reason         string                          `json:"reason"`
}

type DocbankImagePage struct {
	PreviewToken string                         `json:"preview_token"`
	Applied      bool                           `json:"applied"`
	After        string                         `json:"after"`
	Files        []DocbankImagePreview          `json:"files"`
	Profile      docbankmedia.ProcessingProfile `json:"profile"`
}

func (s *Server) registerImageBackfill(api huma.API) {
	op := rawAPIV1Operation("backfillDocbankImages", http.MethodPost, "/integrations/docbank/attachments/backfill/images", "Preview or enroll one page of delivered images for text extraction")
	op.Errors = append(op.Errors, http.StatusConflict, http.StatusServiceUnavailable)
	huma.Register(api, op, func(ctx context.Context, in *struct{ Body DocbankImageBackfill }) (*struct{ Body DocbankImagePage }, error) {
		if s.cfg == nil || !s.cfg.Integrations.Docbank.Enabled || !s.cfg.Integrations.Docbank.AttachmentUploadConsent || s.cfg.Integrations.Docbank.ImageProfile == "" {
			return nil, huma.Error409Conflict("enable Docbank, attachment_upload_consent and image_profile first")
		}
		r := s.docbankAttachments
		if r == nil || r.Store == nil || r.Client == nil || s.scheduler == nil || !s.scheduler.IsJobScheduled(DocbankAttachmentMirrorJob) {
			return nil, huma.Error503ServiceUnavailable("attachment mirror unavailable")
		}
		name := s.cfg.Integrations.Docbank.ImageProfile
		profile, err := r.Client.Profile(ctx, name)
		if err != nil {
			return nil, huma.Error503ServiceUnavailable("image_profile unavailable in Docbank")
		}
		files, err := r.Store.DocbankImages(ctx, r.Destination, name, profile.Fingerprint, in.Body.After, in.Body.Limit, false)
		if err != nil {
			return nil, huma.Error500InternalServerError("read delivered images")
		}
		page := DocbankImagePage{Applied: in.Body.Apply, Profile: profile, Files: []DocbankImagePreview{}}
		for _, d := range files {
			sel := docbankmedia.ProcessingSelector{NodeID: d.NodeID, ContentVersionID: d.VersionID, Profile: name}
			plan, reason, err := r.Client.PlanImage(ctx, sel, profile)
			if err != nil {
				reason = "blocked:" + docbankmedia.ImageErrorReason(err)
			}

			page.Files = append(page.Files, DocbankImagePreview{Name: d.Name, ContentHash: d.ContentHash, Selector: sel, Plan: plan, Reason: reason})
			page.After = d.ContentHash
		}
		// Bind the review to receipts and disclosure, excluding mutable job progress.
		reviewed, err := json.Marshal([]any{r.Destination, name, in.Body.After, in.Body.Limit, profile, page.Files}, json.Deterministic(true))
		if err != nil {
			return nil, huma.Error500InternalServerError("encode image preview")
		}
		digest := sha256.Sum256(reviewed)
		page.PreviewToken = hex.EncodeToString(digest[:])
		if in.Body.Apply && in.Body.PreviewToken != page.PreviewToken {
			return nil, huma.Error409Conflict("missing or stale preview token, preview this page again")
		}
		for idx, d := range files {
			item := &page.Files[idx]
			item.Outcome, item.TextState, item.EmbeddingState = d.Outcome, d.TextState, d.EmbeddingState
			files[idx].Outcome = item.Reason
			files[idx].ReviewedPlan = item.Plan.Fingerprint
		}
		if in.Body.Apply && len(files) > 0 {
			if err := r.Store.EnrollDocbankImages(ctx, r.Destination, name, profile.Fingerprint, files); err != nil {
				return nil, huma.Error500InternalServerError("enroll delivered images")
			}
			if _, err := s.scheduler.StartJob(DocbankAttachmentMirrorJob, false); err != nil {
				return nil, huma.Error503ServiceUnavailable("start attachment mirror job")
			}
		}
		return &struct{ Body DocbankImagePage }{Body: page}, nil
	})
}
