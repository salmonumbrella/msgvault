package api

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/emailtags"
)

func validActionKey(w http.ResponseWriter, present bool, key string) bool {
	if !present {
		return true
	}
	if emailtags.ValidateActionKey(key) != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "action_key must contain 1–128 bytes")
		return false
	}
	return true
}

type ProviderActionStore interface {
	ListProviderActions(ctx context.Context, q emailtags.ActionQuery, grant *agentgrant.Grant) (*emailtags.ActionList, error)
}

func (s *Server) registerProviderActions(api huma.API) {
	op := rawAPIV1Operation("listProviderActions", http.MethodGet, "/provider-actions", "List local tag and archive receipts, newest first")
	op.Parameters = []*huma.Param{
		queryIntegerParam("message_id", "Archived message or a message in the Beeper chat"),
		queryStringParam("action_key", "Exact step key", false),
		queryBooleanParam("failed", "Show only failed steps"),
		queryIntegerParam("limit", "Page size (1–100, default 50)"),
		queryIntegerParam("offset", "Rows to skip (0–1000000)"),
	}
	op.Responses = jsonResponsesFor[emailtags.ActionList](api)
	registerRawHumaRoute(api, op, s.handleProviderActions)
}

func (s *Server) handleProviderActions(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	grant := s.requestAuthentication(r).Grant
	if grant == nil && !s.apiRequestAuthorized(r) {
		writeError(w, 401, "unauthorized", "Authorization required")
		return
	}
	if grant != nil && !grant.HasPermission(agentgrant.PermissionMessageArchive) {
		writeError(w, 403, "permission_denied", "Agent grant requires message.archive")
		return
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid provider action query encoding")
		return
	}
	q := emailtags.ActionQuery{Key: strings.TrimSpace(values.Get("action_key")), Limit: 50}
	valid := true
	for key, v := range values {
		if len(v) != 1 {
			valid = false
			break
		}
		var err error
		switch key {
		case "message_id":
			q.MessageID, err = strconv.ParseInt(v[0], 10, 64)
			valid = q.MessageID > 0
		case "failed":
			q.Failed, err = strconv.ParseBool(v[0])
		case "limit":
			q.Limit, err = strconv.Atoi(v[0])
		case "offset":
			q.Offset, err = strconv.Atoi(v[0])
		case "action_key":
			valid = emailtags.ValidateActionKey(q.Key) == nil
		default:
			valid = false
		}
		if err != nil || !valid {
			valid = false
			break
		}
	}
	if !valid || q.Limit < 1 || q.Limit > 100 || q.Offset < 0 || q.Offset > 1000000 || q.MessageID == 0 && (grant != nil || q.Key == "" && !q.Failed) {
		writeError(w, 400, "invalid_request", "Provide a message_id, action_key or failed=true and valid pagination. Agents require message_id.")
		return
	}
	backend, ok := s.store.(ProviderActionStore)
	if !ok {
		writeError(w, 503, "actions_unavailable", "Provider actions unavailable")
		return
	}
	list, err := backend.ListProviderActions(r.Context(), q, grant)
	if err != nil {
		s.writeEmailTagError(w, err)
		return
	}
	writeJSON(w, 200, list)
}
