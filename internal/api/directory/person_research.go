package directory

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/enrichment"
)

type StartPersonResearchRequest struct {
	ProfileFingerprint string `json:"profile_fingerprint"`
	IdempotencyKey     string `json:"idempotency_key"`
}

type StartPersonResearchResponse struct {
	RunID int64 `json:"run_id"`
}

func (resolve Routes) registerPersonResearchRoutes(api huma.API) {
	start := apiwire.NewOperation("startPersonResearch", http.MethodPost, "/people/{id}/research/runs", "Start a web lookup for one person")
	start.RequestBody = apiwire.JSONRequestBodyFor[StartPersonResearchRequest](api)
	start.Responses = apiwire.JSONResponsesFor[StartPersonResearchResponse](api, http.StatusAccepted)
	link := apiwire.NewOperation("savePersonResearchLink", http.MethodPost, "/people/{id}/research/citations/{citation_id}/link", "Save a cited page as a person's link")
	link.Responses = apiwire.JSONResponsesFor[store.PersonContactPoint](api, http.StatusCreated)
	takeBack := apiwire.NewOperation("takeBackPersonResearch", http.MethodPost, "/people/{id}/research/attempts/{attempt_id}/take-back", "Take back a lookup that found someone else")
	takeBack.Responses = apiwire.JSONResponsesFor[store.PersonResearchTakeBack](api)
	for _, op := range []*huma.Operation{&start, &link, &takeBack} {
		AddPersonIDParameter(op)
		apiwire.AddErrorResponses(api, op.Responses, http.StatusBadRequest, http.StatusUnauthorized, http.StatusNotFound,
			http.StatusConflict, http.StatusUnprocessableEntity, http.StatusInternalServerError, http.StatusServiceUnavailable)
	}
	addPositiveInt64PathParameter(&takeBack, "attempt_id", "Research attempt ID")
	apiwire.RegisterRawRoute(api, takeBack, resolve.bind((*Handler).handleTakeBackPersonResearch))
	addPositiveInt64PathParameter(&link, "citation_id", "Research citation ID")
	apiwire.RegisterRawRoute(api, start, resolve.bind((*Handler).handleStartPersonResearch))
	apiwire.RegisterRawRoute(api, link, resolve.bind((*Handler).handleSavePersonResearchLink))
}

func (s *Handler) handleStartPersonResearch(w http.ResponseWriter, r *http.Request) {
	id, ok := PersonProfileID(w, r)
	if !ok {
		return
	}
	var body StartPersonResearchRequest
	if !apiwire.DecodeEntityRequest(w, r, &body, "person research") {
		return
	}
	if key := strings.TrimSpace(body.IdempotencyKey); key == "" || len(key) > 128 {
		apiwire.WriteError(w, http.StatusBadRequest, "bad_request", "The idempotency key must be 1 to 128 bytes after trimming whitespace")
		return
	}
	research, ok := s.Store.(interface {
		StartPersonResearchContext(ctx context.Context, personID int64, fingerprint, key string) (int64, error)
	})
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "research_unavailable", "Person research is unavailable")
		return
	}
	runID, err := research.StartPersonResearchContext(r.Context(), id, body.ProfileFingerprint, body.IdempotencyKey)
	switch {
	case err == nil:
		apiwire.WriteJSON(w, http.StatusAccepted, StartPersonResearchResponse{RunID: runID})
	case errors.Is(err, enrichment.ErrResearchDisabled):
		apiwire.WriteError(w, http.StatusConflict, "research_disabled", "Person enrichment is off. Turn it on or fix its setup, then restart msgvault")
	case errors.Is(err, enrichment.ErrInvalidProfile):
		apiwire.WriteError(w, http.StatusUnprocessableEntity, "invalid_profile", "No enabled provider has this profile_fingerprint. Copy it from msgvault person enrichment status")
	case errors.Is(err, enrichment.ErrNotTracked):
		apiwire.WriteError(w, http.StatusConflict, "research_not_tracked", "Track this person before starting a lookup")
	case errors.Is(err, personenrichment.ErrConsentRequired):
		apiwire.WriteError(w, http.StatusConflict, "research_not_consented", "Grant consent for this provider's current policy with msgvault person enrichment consent")
	case errors.Is(err, enrichment.ErrResearchInProgress):
		apiwire.WriteError(w, http.StatusConflict, "research_in_progress", "This provider already has an unfinished lookup for this person. Wait for it to finish")
	case errors.Is(err, enrichment.ErrManualRunIdempotencyConflict):
		apiwire.WriteError(w, http.StatusConflict, "idempotency_conflict", "This idempotency key was used for another person or provider policy. Use a new key")
	default:
		s.writePersonProfileValueError(w, err)
	}
}

func (s *Handler) handleSavePersonResearchLink(w http.ResponseWriter, r *http.Request) {
	id, ok := PersonProfileID(w, r)
	if !ok {
		return
	}
	citation, ok := personMergePositivePathID(w, r, "citation_id", "invalid_citation_id", "Citation ID")
	if !ok {
		return
	}
	research, ok := s.Store.(interface {
		SavePersonResearchLinkContext(ctx context.Context, personID, citationID int64) (*store.PersonContactPoint, error)
	})
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "research_unavailable", "Person research is unavailable")
		return
	}
	point, err := research.SavePersonResearchLinkContext(r.Context(), id, citation)
	switch {
	case err == nil:
		apiwire.WriteJSON(w, http.StatusCreated, point)
	case errors.Is(err, store.ErrContactPointExists):
		apiwire.WriteError(w, http.StatusConflict, "contact_point_exists", err.Error())
	case errors.Is(err, store.ErrUnsupportedURL):
		apiwire.WriteError(w, http.StatusUnprocessableEntity, "unsupported_url", err.Error())
	default:
		s.writePersonProfileValueError(w, err)
	}
}

func (s *Handler) handleTakeBackPersonResearch(w http.ResponseWriter, r *http.Request) {
	id, ok := PersonProfileID(w, r)
	if !ok {
		return
	}
	attempt, ok := personMergePositivePathID(w, r, "attempt_id", "invalid_attempt_id", "Attempt ID")
	if !ok {
		return
	}
	research, ok := s.Store.(interface {
		TakeBackPersonResearchAttemptContext(ctx context.Context, personID, attemptID int64) (*store.PersonResearchTakeBack, error)
	})
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "research_unavailable", "Person research is unavailable")
		return
	}
	answer, err := research.TakeBackPersonResearchAttemptContext(r.Context(), id, attempt)
	switch {
	case err == nil:
		apiwire.WriteJSON(w, http.StatusOK, answer)
	case errors.Is(err, enrichment.ErrResearchInProgress):
		apiwire.WriteError(w, http.StatusConflict, "research_in_progress", "Wait for this lookup to finish")
	case errors.Is(err, store.ErrProfileValueNotFound):
		apiwire.WriteError(w, http.StatusNotFound, "profile_value_not_found", "This person has no lookup with that ID")
	default:
		s.writePersonProfileValueError(w, err)
	}
}
