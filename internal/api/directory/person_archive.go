package directory

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/store"
)

type PersonArchiveStore interface {
	GetPersonArchiveContext(ctx context.Context, personID int64) (*store.PersonArchive, error)
	SetPersonArchiveContext(ctx context.Context, personID int64, archived bool) (*store.PersonArchive, error)
	SetPeopleArchiveContext(ctx context.Context, personIDs []int64, archived bool) ([]int64, error)
}

type PersonArchiveRequest struct {
	Archived *bool `json:"archived" nullable:"false"`
}

type PeopleArchiveRequest struct {
	PersonArchiveRequest

	PersonIDs []int64 `json:"person_ids" minItems:"1" maxItems:"500"`
}

type PeopleArchiveResponse struct {
	ChangedPersonIDs []int64 `json:"changed_person_ids" nullable:"false"`
}

func (resolve Routes) RegisterPersonArchiveRoutes(api huma.API) {
	get := apiwire.NewOperation("getPersonArchive", http.MethodGet, "/people/{id}/archive", "Check whether a person is archived")
	AddPersonIDParameter(&get)
	get.Responses = apiwire.JSONResponsesFor[store.PersonArchive](api)
	apiwire.AddErrorResponses(api, get.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, get, resolve.bind((*Handler).handlePersonArchive))

	put := apiwire.NewOperation("setPersonArchive", http.MethodPut, "/people/{id}/archive", "Archive or restore a person")
	AddPersonIDParameter(&put)
	put.RequestBody = apiwire.JSONRequestBodyFor[PersonArchiveRequest](api)
	put.Responses = apiwire.JSONResponsesFor[store.PersonArchive](api)
	apiwire.AddErrorResponses(api, put.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, put, resolve.bind((*Handler).handlePersonArchive))

	batch := apiwire.NewOperation("setPeopleArchive", http.MethodPost, "/people/archive", "Archive or restore people together")
	batch.RequestBody = apiwire.JSONRequestBodyFor[PeopleArchiveRequest](api)
	batch.Responses = apiwire.JSONResponsesFor[PeopleArchiveResponse](api)
	apiwire.AddErrorResponses(api, batch.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, batch, resolve.bind((*Handler).handlePeopleArchive))
}

func (s *Handler) personArchiveStore(w http.ResponseWriter) (PersonArchiveStore, bool) {
	a, ok := s.Store.(PersonArchiveStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "persons_unavailable", "Person profiles are unavailable")
	}
	return a, ok
}

func (s *Handler) handlePersonArchive(w http.ResponseWriter, r *http.Request) {
	a, ok := s.personArchiveStore(w)
	if !ok {
		return
	}
	id, ok := PersonProfileID(w, r)
	if !ok {
		return
	}
	var state *store.PersonArchive
	var err error
	if r.Method == http.MethodPut {
		var req PersonArchiveRequest
		if !DecodePersonRequest(w, r, &req) {
			return
		}
		if req.Archived == nil {
			apiwire.WriteError(w, http.StatusBadRequest, "bad_request", "archived is required")
			return
		}
		state, err = a.SetPersonArchiveContext(r.Context(), id, *req.Archived)
	} else {
		state, err = a.GetPersonArchiveContext(r.Context(), id)
	}
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, state)
}

func (s *Handler) handlePeopleArchive(w http.ResponseWriter, r *http.Request) {
	a, ok := s.personArchiveStore(w)
	if !ok {
		return
	}
	var req PeopleArchiveRequest
	if !DecodePersonRequest(w, r, &req) {
		return
	}
	if req.Archived == nil || len(req.PersonIDs) == 0 {
		apiwire.WriteError(w, http.StatusBadRequest, "bad_request", "archived and at least one person ID are required")
		return
	}
	changed, err := a.SetPeopleArchiveContext(r.Context(), req.PersonIDs, *req.Archived)
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PeopleArchiveResponse{ChangedPersonIDs: changed})
}
