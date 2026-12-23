package api

import (
	"context"
	"net/http"
	"strconv"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/emailtags"
)

// MessageReadStore authorizes the exact source before provider access.
type MessageReadStore interface {
	MarkMessageRead(ctx context.Context, id int64, change emailtags.ReadChange, grant *agentgrant.Grant) (*emailtags.ReadResult, error)
}

func registerMessageReadRoute(api huma.API) {
	op := rawAPIV1Operation("markMessageRead", http.MethodPost, "/messages/{id}/read", "Mark a Beeper chat read or unread")
	op.Parameters = []*huma.Param{param("id", "path", huma.TypeInteger, "Archived message ID", true)}
	op.RequestBody = jsonRequestBodyFor[emailtags.ReadChange](api)
	op.Responses = jsonResponsesFor[emailtags.ReadResult](api)
	for key, response := range jsonResponsesFor[emailtags.MessageTagError](api, 400, 403, 404, 409, 500, 501, 502, 503) {
		if key != "default" {
			op.Responses[key] = response
		}
	}
	registerRawHumaRoute(api, op, withServer((*Server).handleMessageRead))
}

func decodeReadChange(w http.ResponseWriter, r *http.Request, change *emailtags.ReadChange) bool {
	fields, ok := decodeEntityRequestFields(w, r, change, "message read")
	if !ok {
		return false
	}
	if string(fields["dry_run"]) == "null" || string(fields["all"]) == "null" {
		writeError(w, http.StatusBadRequest, "invalid_request", "dry_run and all must be true or false")
		return false
	}
	return true
}

func (s *Server) handleMessageRead(w http.ResponseWriter, r *http.Request) {
	auth := s.requestAuthentication(r)
	if !s.apiRequestAuthorized(r) && auth.Grant == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Owner or delegated authorization is required")
		return
	}
	if auth.Grant != nil && !auth.Grant.HasPermission(agentgrant.PermissionMessageMarkRead) {
		writeError(w, http.StatusForbidden, "permission_denied", "Agent grant requires message.mark_read")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "message ID must be a positive integer")
		return
	}
	var change emailtags.ReadChange
	if !decodeReadChange(w, r, &change) {
		return
	}
	if change.Read == nil || (change.All && !*change.Read) {
		writeError(w, http.StatusBadRequest, "invalid_request", "read is required and all requires read=true")
		return
	}
	backend, ok := s.store.(MessageReadStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "provider_unavailable", "Read state is unavailable")
		return
	}
	result, err := backend.MarkMessageRead(r.Context(), id, change, auth.Grant)
	w.Header().Set("Cache-Control", "no-store")
	if err != nil {
		s.writeEmailTagError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, result)
}
