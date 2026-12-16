package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/store"
)

type UnsolicitedStore interface {
	MessageUnsolicitedContext(ctx context.Context, id int64) (*store.MessageUnsolicited, error)
	EvaluateMessageUnsolicitedContext(ctx context.Context, id int64, automatedRule bool) (*store.MessageUnsolicited, error)
}

type UnsolicitedEvaluation struct {
	AutomatedOutreachRule bool `json:"automated_outreach_rule,omitempty"`
}

func (s *Server) registerUnsolicitedRoutes(api huma.API) {
	const path = "/messages/{id}/unsolicited"
	get := rawAPIV1Operation("getUnsolicitedStatus", http.MethodGet, path, "Read the local unsolicited status without evaluating the message")
	post := rawAPIV1Operation("evaluateMessageUnsolicited", http.MethodPost, path, "Evaluate prior contact and store a local result for one message")
	post.RequestBody = jsonRequestBodyFor[UnsolicitedEvaluation](api)
	for _, op := range []huma.Operation{get, post} {
		addPositiveInt64PathParameter(&op, "id", "Archive message ID")
		op.Responses = jsonResponsesFor[store.MessageUnsolicited](api)
		addErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusServiceUnavailable)
		registerRawHumaRoute(api, op, s.handleUnsolicited)
	}
}

func (s *Server) handleUnsolicited(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id, err := positivePathID(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "Expected a positive message ID")
		return
	}
	backend, ok := s.store.(UnsolicitedStore)
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "Triage storage unavailable")
		return
	}
	var result *store.MessageUnsolicited
	if r.Method == http.MethodPost {
		var in UnsolicitedEvaluation
		fields, ok := decodeEntityRequestFields(w, r, &in, "unsolicited evaluation")
		if !ok {
			return
		}
		if v, present := fields["automated_outreach_rule"]; present && isJSONNull(v) {
			writeError(w, http.StatusBadRequest, "bad_request", "Expected a boolean")
			return
		}
		result, err = backend.EvaluateMessageUnsolicitedContext(r.Context(), id, in.AutomatedOutreachRule)
	} else {
		result, err = backend.MessageUnsolicitedContext(r.Context(), id)
	}
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, result)
	case errors.Is(err, store.ErrMessageNotFound):
		writeError(w, http.StatusNotFound, "message_not_found", "Message not found")
	default:
		writeError(w, http.StatusServiceUnavailable, "service_unavailable", "Triage storage unavailable")
	}
}
