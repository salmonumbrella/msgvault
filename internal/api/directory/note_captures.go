package directory

import (
	"context"
	"encoding/json/v2"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
)

type NoteCaptureRunner func(ctx context.Context, personID, entryID int64) (*store.NoteCapture, error)
type NoteCaptureStore interface {
	ListPersonNoteCapturesContext(ctx context.Context, personID int64, status string, limit int) ([]store.NoteCapture, error)
	DecideNoteCaptureContext(ctx context.Context, captureID int64, decisions []store.NoteCaptureDecision) (*store.NoteCapture, error)
}

type CaptureDayEntryRequest struct {
	PersonID int64 `json:"person_id" minimum:"1"`
}

type DecideNoteCaptureRequest struct {
	Decisions []store.NoteCaptureDecision `json:"decisions" minItems:"1"`
}

type NoteCapturesResponse struct {
	Captures []store.NoteCapture `json:"captures"`
}

func (resolve Routes) RegisterNoteCaptureRoutes(api huma.API) {
	capture := apiwire.NewOperation("captureDayEntry", http.MethodPost, "/days/entries/{id}/capture", "Propose profile details from one authored note")
	capture.Parameters = []*huma.Param{activityPathIDParam()}
	capture.RequestBody = apiwire.JSONRequestBodyFor[CaptureDayEntryRequest](api)
	capture.Responses = apiwire.JSONResponsesFor[store.NoteCapture](api)
	apiwire.AddErrorResponses(api, capture.Responses, 400, 401, 403, 404, 409, 415, 422, 429, 500, 502)
	apiwire.RegisterRawRoute(api, capture, resolve.bind((*Handler).captureDayEntry))

	list := apiwire.NewOperation("listPersonNoteCaptures", http.MethodGet, "/people/{id}/note-captures", "List a person's latest note captures")
	AddPersonIDParameter(&list)
	list.Parameters = append(list.Parameters, apiwire.QueryStringParam("status", "Filter by capture status", false))
	list.Responses = apiwire.JSONResponsesFor[NoteCapturesResponse](api)
	apiwire.AddErrorResponses(api, list.Responses, 400, 401, 403, 500, 503)
	apiwire.RegisterRawRoute(api, list, resolve.bind((*Handler).listPersonNoteCaptures))

	decide := apiwire.NewOperation("decideNoteCapture", http.MethodPost, "/note-captures/{id}/decisions", "Accept or reject numbered proposals from a note")
	decide.Parameters = []*huma.Param{activityPathIDParam()}
	decide.RequestBody = apiwire.JSONRequestBodyFor[DecideNoteCaptureRequest](api)
	decide.Responses = apiwire.JSONResponsesFor[store.NoteCapture](api)
	apiwire.AddErrorResponses(api, decide.Responses, 400, 401, 403, 404, 415, 500, 503)
	apiwire.RegisterRawRoute(api, decide, resolve.bind((*Handler).decideNoteCapture))
}

func (s *Handler) captureDayEntry(w http.ResponseWriter, r *http.Request) {
	id, err := positivePathID(r)
	var body CaptureDayEntryRequest
	if _, ok := DecodePersonRequestFields(w, r, &body); !ok {
		return
	}
	if err != nil || body.PersonID < 1 {
		apiwire.WriteError(w, 400, "bad_request", "Choose a note and a person.")
		return
	}
	run := s.CaptureRunner()
	if run == nil {
		writeCaptureError(w, peoplesweep.ErrNoteCaptureNotConfigured)
		return
	}
	capture, err := run(r.Context(), body.PersonID, id)
	if err != nil {
		writeCaptureError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, capture)
}

func (s *Handler) listPersonNoteCaptures(w http.ResponseWriter, r *http.Request) {
	st, ok := s.Store.(NoteCaptureStore)
	if !ok {
		apiwire.WriteError(w, 503, "unavailable", "Note captures unavailable")
		return
	}
	id, ok := PersonProfileID(w, r)
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	switch status {
	case "", "proposed", "reviewed", "stale", "running", "failed":
	default:
		apiwire.WriteError(w, 400, "bad_request", "Unknown capture status")
		return
	}
	captures, err := st.ListPersonNoteCapturesContext(r.Context(), id, status, store.DailyNoteDefaultLimit)
	if err != nil {
		writeCaptureError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, NoteCapturesResponse{Captures: captures})
}

func (s *Handler) decideNoteCapture(w http.ResponseWriter, r *http.Request) {
	st, ok := s.Store.(NoteCaptureStore)
	if !ok {
		apiwire.WriteError(w, 503, "unavailable", "Note captures unavailable")
		return
	}
	id, err := positivePathID(r)
	if err != nil {
		apiwire.WriteError(w, 400, "bad_request", "Choose a capture.")
		return
	}
	var body DecideNoteCaptureRequest
	fields, ok := DecodePersonRequestFields(w, r, &body)
	if !ok {
		return
	}
	// Only an explicit false rejects a proposal.
	var choices []struct {
		Accept *bool `json:"accept"`
	}
	if err := json.Unmarshal(fields["decisions"], &choices); err != nil {
		apiwire.WriteError(w, 400, "bad_request", "Choose at least one item to accept or reject.")
		return
	}
	for _, choice := range choices {
		if choice.Accept == nil {
			apiwire.WriteError(w, 400, "bad_request", "Set accept to true or false for each decision.")
			return
		}
	}
	capture, err := st.DecideNoteCaptureContext(r.Context(), id, body.Decisions)
	if err != nil {
		writeCaptureError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, capture)
}

func writeCaptureError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNoteCaptureDecision):
		apiwire.WriteError(w, 400, "bad_request", err.Error())
	case errors.Is(err, store.ErrNoteCaptureNotFound), errors.Is(err, store.ErrDailyNoteEntryNotFound), errors.Is(err, store.ErrPersonNotFound):
		apiwire.WriteError(w, 404, "note_capture_not_found", "Check the note, capture and person IDs.")
	case errors.Is(err, peoplesweep.ErrNoteCaptureNotConfigured), errors.Is(err, peoplesweep.ErrPersonSweepConsentRevoked):
		apiwire.WriteError(w, 409, "note_capture_not_configured", "In Settings, People, check a people provider, grant consent, and select it. If you changed the provider, run msgvault daemon restart.")
	case errors.Is(err, peoplesweep.ErrNoteCaptureSourceNotAllowed):
		apiwire.WriteError(w, 409, "note_capture_source_not_allowed", "The selected people provider may not read your notes yet. Run msgvault person provider set <name> --source ... --source authored_note --yes, listing every source to keep because the list replaces the old one. Review the consent text before running msgvault person provider consent <name> --yes and msgvault daemon restart.")
	case errors.Is(err, peoplesweep.ErrNoteCapturePolicyRefused):
		apiwire.WriteError(w, 409, "note_capture_policy_refused", err.Error())
	case errors.Is(err, peoplesweep.ErrNoteCaptureEntryMismatch):
		apiwire.WriteError(w, 422, "note_capture_entry_mismatch", "Choose a person linked to this note. If the note just changed, try again.")
	case errors.Is(err, peoplesweep.ErrBudgetExceeded), errors.Is(err, peoplesweep.ErrBudgetOverflow):
		apiwire.WriteError(w, 429, "note_capture_budget_exhausted", "Review the people provider budget or try again tomorrow.")
	case errors.Is(err, peoplesweep.ErrNoteCaptureProviderFailed):
		apiwire.WriteError(w, 502, "note_capture_provider_failed", "Check the people provider and capture the note again.")
	default:
		if !apiwire.WriteIfContextError(w, err) {
			apiwire.WriteError(w, 500, "note_capture_failed", "Could not process the note capture.")
		}
	}
}
