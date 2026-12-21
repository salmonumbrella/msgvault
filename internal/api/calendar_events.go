package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/sourcescope"
	"go.kenn.io/msgvault/internal/store"
)

type CalendarEventStore interface {
	PrepareMeetingContext(ctx context.Context, ref string, includeInternal bool) (store.MeetingPrep, error)
	ListCalendarOccurrencesContext(ctx context.Context, from, to time.Time) (store.CalendarOccurrencePage, error)
}

func (s *Server) registerCalendarEventsRoute(api huma.API) {
	op := rawAPIV1Operation("listCalendarEvents", http.MethodGet, "/calendar/events", "List archived calendar occurrences")
	op.Tags = []string{"Calendar"}
	op.Parameters = []*huma.Param{
		{Name: "from", In: "query", Required: true, Schema: &huma.Schema{Type: "string", Format: "date-time"}},
		{Name: "to", In: "query", Required: true, Schema: &huma.Schema{Type: "string", Format: "date-time"}},
	}
	op.Responses = jsonResponsesFor[store.CalendarOccurrencePage](api)
	op.Errors = []int{400, 401, 403, 500, 503}
	addErrorResponses(api, op.Responses, op.Errors...)
	registerRawHumaRoute(api, op, s.handleCalendarEvents)

	prep := rawAPIV1Operation("prepareMeeting", http.MethodGet, "/calendar/events/{ref}/prep", "Select person cards for a calendar occurrence (owner only)")
	prep.Tags = []string{"Calendar"}
	prep.Parameters = []*huma.Param{pathStringParam("ref", "Archived calendar occurrence reference"), queryBooleanParam("include_internal", "Preserve invitation order across domains")}
	prep.Responses = jsonResponsesFor[store.MeetingPrep](api)
	addErrorResponses(api, prep.Responses, 400, 401, 403, 404, 500, 503)
	registerRawHumaRoute(api, prep, s.handlePrepareMeeting)
}
func (s *Server) handleCalendarEvents(w http.ResponseWriter, r *http.Request) {
	from, err := time.Parse(time.RFC3339, r.URL.Query().Get("from"))
	if err != nil {
		writeError(w, 400, "invalid_argument", "from must be RFC3339")
		return
	}
	to, err := time.Parse(time.RFC3339, r.URL.Query().Get("to"))
	if err != nil || to.Before(from) || to.Equal(from) && to.Format(time.DateOnly) <= from.Format(time.DateOnly) {
		writeError(w, 400, "invalid_argument", "to must be RFC3339 and after from")
		return
	}
	backend, ok := s.store.(CalendarEventStore)
	if !ok {
		writeError(w, 503, "calendar_unavailable", "Archived calendar events are unavailable")
		return
	}
	ctx := r.Context()
	if s.requestAuthentication(r).Grant != nil {
		ctx = sourcescope.WithSourceIDs(ctx, agentReadSourceIDs(r))
	}
	page, err := backend.ListCalendarOccurrencesContext(ctx, from, to)
	if err != nil {
		if errors.Is(err, store.ErrQueryTooBroad) {
			writeError(w, 400, "query_too_broad", err.Error())
			return
		}
		if s.writeIfContextError(w, err) {
			return
		}
		writeError(w, 500, "calendar_failed", err.Error())
		return
	}
	if !s.maskCalendarOccurrences(w, r, page.Occurrences) {
		return
	}
	writeJSON(w, 200, page)
}

func (s *Server) handlePrepareMeeting(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var include bool
	if values, ok := r.URL.Query()["include_internal"]; ok {
		var err error
		include, err = strconv.ParseBool(values[0])
		if len(values) != 1 || err != nil {
			writeError(w, 400, "invalid_argument", "include_internal must be a single boolean")
			return
		}
	}
	backend, ok := s.store.(CalendarEventStore)
	if !ok {
		writeError(w, 503, "calendar_unavailable", "Archived calendar events are unavailable")
		return
	}
	result, err := backend.PrepareMeetingContext(r.Context(), r.PathValue("ref"), include)
	switch {
	case err == nil:
		writeJSON(w, 200, result)
	case errors.Is(err, store.ErrCalendarOccurrenceNotFound):
		writeError(w, 404, "not_found", "Calendar occurrence not found")
	case errors.Is(err, store.ErrInvalidActivityRequest):
		writeError(w, 400, "invalid_argument", err.Error())
	case errors.Is(err, store.ErrQueryTooBroad):
		writeError(w, 400, "query_too_broad", err.Error())
	default:
		if !s.writeIfContextError(w, err) {
			writeError(w, 500, "calendar_failed", "Could not prepare meeting")
		}
	}
}
