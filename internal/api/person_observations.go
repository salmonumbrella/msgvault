package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/store"
)

type PersonObservationsResponse struct {
	Observations []store.PersonObservation `json:"observations"`
}

func registerPersonObservationRoutes(api huma.API) {
	op := rawAPIV1Operation("listPersonObservations", http.MethodGet, "/people/{id}/observations", "List a person's own statements, newest first")
	addPersonIDParameter(&op)
	op.Parameters = append(op.Parameters, queryBooleanParam("include_sensitive", "Include sensitive statements"))
	op.Responses = jsonResponsesFor[PersonObservationsResponse](api)
	addErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	registerRawHumaRoute(api, op, withServer((*Server).handleListPersonObservations))
}

func (s *Server) handleListPersonObservations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_, id, ok := s.personFactRequestStore(w, r)
	if !ok {
		return
	}
	st, ok := s.store.(interface {
		PersonObservations(ctx context.Context, personID int64, includeSensitive bool) ([]store.PersonObservation, error)
	})
	if !ok {
		writeError(w, http.StatusServiceUnavailable, "observations_unavailable", "Person observations are unavailable")
		return
	}
	sensitive, _, err := queryBool(r, "include_sensitive")
	if err != nil {
		s.rejectBadParam(w, err)
		return
	}
	rows, err := st.PersonObservations(r.Context(), id, sensitive)
	if err != nil {
		s.writePersonFactError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, PersonObservationsResponse{Observations: rows})
}
