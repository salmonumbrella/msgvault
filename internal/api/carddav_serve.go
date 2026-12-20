package api

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/carddav"
	"go.kenn.io/msgvault/internal/store"
)

func (s *Server) davMiddleware(next http.Handler) http.Handler {
	limited := RateLimitMiddleware(s.rateLimiter, nil)(http.HandlerFunc(s.serveDAV))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/carddav" && r.URL.Path != "/dav" && !strings.HasPrefix(r.URL.Path, "/dav/") {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if !s.cfg.Server.CardDAVServe {
			http.NotFound(w, r)
			return
		}
		limited.ServeHTTP(w, r)
	})
}

func (s *Server) serveDAV(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/.well-known/carddav" || r.URL.Path == "/dav" {
		w.Header().Set("Location", "/dav/")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return
	}
	unavailable := func() bool {
		return s.archiveUpgradePending() || s.archiveUpgradeFailedFunc != nil && s.archiveUpgradeFailedFunc() || s.cardDAV == nil || s.cardDAV.store == nil
	}
	if unavailable() {
		http.Error(w, "Book unavailable", http.StatusServiceUnavailable)
		return
	}
	if s.operationGate != nil {
		done, ok := beginGateWorkBounded(r.Context(), s.operationGate, "CardDAV read")
		if !ok {
			http.Error(w, "Book busy", http.StatusServiceUnavailable)
			return
		}
		defer done()
		if unavailable() {
			http.Error(w, "Book unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	id, password, ok := r.BasicAuth()
	if ok {
		var err error
		ok, err = s.cardDAV.store.AuthenticateCardDAVDevice(r.Context(), id, password)
		if err != nil {
			http.Error(w, "Book unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	if !ok {
		w.Header().Set("WWW-Authenticate", `Basic realm="msgvault CardDAV"`)
		http.Error(w, "Device credentials required", http.StatusUnauthorized)
		return
	}
	scheme, host, err := s.effectiveRequestOrigin(r)
	if err != nil {
		http.Error(w, "Invalid origin", http.StatusBadRequest)
		return
	}
	carddav.ServeDAV(w, r, s.cardDAV.store, &url.URL{Scheme: scheme, Host: host})
}

type CardDAVDeviceResponse struct {
	DeviceID string `json:"device_id"`
	Password string `json:"password"`
}
type CardDAVDevicesResponse struct {
	Devices                []string `json:"devices"`
	PendingReviewPersonIDs []int64  `json:"pending_review_person_ids"`
}
type CardDAVDeviceRequest struct {
	DeviceID string `json:"device_id" minLength:"1"`
}
type CardDAVExportRequest struct {
	ApprovalToken *string `json:"approval_token,omitempty" nullable:"false"`
}

func (s *Server) registerCardDAVServeRoutes(api huma.API) {
	const devices = "/carddav/serve/devices"
	const people = "/carddav/serve/people/{person_id}"
	registerCardDAVJSONRoute[CardDAVDeviceResponse](api, "issueCardDAVDevice", "POST", devices, "Issue a read-only CardDAV password once", s.handleCardDAVDevices, 500, 503)
	registerCardDAVJSONRoute[CardDAVDevicesResponse](api, "listCardDAVDevices", "GET", devices, "List CardDAV device IDs and people awaiting review", s.handleCardDAVDevices, 500, 503)
	registerCardDAVJSONRouteWithRequest[CardDAVDeviceRequest, StatusMessageResponse](api, "revokeCardDAVDevice", "POST", devices+"/revoke", "Revoke a CardDAV device password", s.handleCardDAVDevices, 400, 404, 500, 503)
	registerCardDAVIDJSONRoute[carddav.ExportPreview](api, "previewCardDAVExport", "GET", people+"/preview", "person_id", "Preview a locally served vCard", s.handleCardDAVExport, 400, 404, 413, 500, 503)
	registerCardDAVIDJSONRouteWithRequest[CardDAVExportRequest, StatusMessageResponse](api, "enableCardDAVExport", "POST", people, "person_id", "Serve a person in the local People book", s.handleCardDAVExport, 400, 404, 409, 413, 500, 503)
	registerCardDAVIDJSONRoute[StatusMessageResponse](api, "disableCardDAVExport", "DELETE", people, "person_id", "Withdraw a person from the local People book", s.handleCardDAVExport, 400, 404, 500, 503)
}

func (s *Server) localDAVStore(w http.ResponseWriter) *store.Store {
	w.Header().Set("Cache-Control", "no-store")
	if s.cardDAV == nil || s.cardDAV.store == nil || s.archiveUpgradeFailedFunc != nil && s.archiveUpgradeFailedFunc() {
		writeError(w, 503, "carddav_unavailable", "CardDAV archive unavailable")
		return nil
	}
	return s.cardDAV.store
}

func (s *Server) handleCardDAVDevices(w http.ResponseWriter, r *http.Request) {
	st := s.localDAVStore(w)
	if st == nil {
		return
	}
	var result any
	var err error
	switch {
	case strings.HasSuffix(r.URL.Path, "/revoke"):
		var req CardDAVDeviceRequest
		if !decodeCardDAV(w, r, &req) {
			return
		}
		if req.DeviceID == "" {
			writeError(w, 400, "bad_request", "device_id is required")
			return
		}
		err = st.RevokeCardDAVDevice(r.Context(), req.DeviceID)
		if errors.Is(err, sql.ErrNoRows) {
			writeError(w, 404, "not_found", "Device not found")
			return
		}
		result = StatusMessageResponse{Status: "ok", Message: "Device revoked"}
	case r.Method == http.MethodPost:
		var device CardDAVDeviceResponse
		device.DeviceID, device.Password, err = st.IssueCardDAVDevice(r.Context())
		result = device
	default:
		var list CardDAVDevicesResponse
		list.Devices, err = st.CardDAVDevices(r.Context())
		if err == nil {
			list.PendingReviewPersonIDs, err = st.PendingCardDAVExportReviews(r.Context())
		}
		result = list
	}
	if err != nil {
		writeError(w, 500, "carddav_failed", "Device operation failed")
		return
	}
	writeJSON(w, 200, result)
}

func (s *Server) handleCardDAVExport(w http.ResponseWriter, r *http.Request) {
	st := s.localDAVStore(w)
	if st == nil {
		return
	}
	id, err := cardDAVPositivePathID(r, "person_id")
	if err != nil {
		writeError(w, 400, "bad_request", err.Error())
		return
	}
	if r.Method == http.MethodDelete {
		err = st.DisableCardDAVExport(r.Context(), id)
	} else {
		// Omission keeps the default. Explicit JSON null clears either pointer.
		req := &CardDAVExportRequest{ApprovalToken: new("")}
		enable := r.Method == http.MethodPost
		if enable && !decodeCardDAV(w, r, &req) {
			return
		}
		if req == nil || req.ApprovalToken == nil {
			writeError(w, 400, "bad_request", "Expected an object with an optional string approval_token")
			return
		}
		var preview carddav.ExportPreview
		preview, err = carddav.ReviewExport(r.Context(), st, id, enable, *req.ApprovalToken)
		if err == nil && !enable {
			writeJSON(w, 200, preview)
			return
		}
	}
	switch {
	case errors.Is(err, store.ErrPersonNotFound):
		writeError(w, 404, "not_found", "Person not found")
	case errors.Is(err, store.ErrCardDAVReviewStale):
		writeError(w, 409, "review_required", "Preview and approve the current local vCard")
	case errors.Is(err, carddav.ErrCardDAVPreviewTooLarge):
		writeError(w, 413, "too_large", "Card too large to review")
	case err != nil:
		writeError(w, 500, "carddav_failed", "Local export failed")
	default:
		writeJSON(w, 200, StatusMessageResponse{Status: "ok", Message: "Local export updated"})
	}
}
