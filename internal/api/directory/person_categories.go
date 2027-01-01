package directory

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/store"
)

type PersonCategoryStore interface {
	ListPersonCategorySummariesContext(ctx context.Context) ([]store.PersonCategorySummary, error)
	RenamePersonCategoryContext(ctx context.Context, from, to string) (int64, error)
	DeletePersonCategoryContext(ctx context.Context, value string) (int64, error)
}

type PersonCategoriesResponse struct {
	Categories []store.PersonCategorySummary `json:"categories"`
}

type RenamePersonCategoryRequest struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type DeletePersonCategoryRequest struct {
	Value string `json:"value"`
}

type PersonCategoryChangeResponse struct {
	AffectedPeople int64 `json:"affected_people"`
}

func (resolve Routes) RegisterPersonCategoryRoutes(api huma.API) {
	list := apiwire.NewOperation("listPersonCategories", http.MethodGet, "/people/categories",
		"List current tags and the number of people with each tag")
	list.Responses = apiwire.JSONResponsesFor[PersonCategoriesResponse](api)
	apiwire.AddErrorResponses(api, list.Responses, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, list, resolve.bind((*Handler).handleListPersonCategories))

	rename := apiwire.NewOperation("renamePersonCategory", http.MethodPost, "/people/categories/rename",
		"Rename a tag for everyone, merging it with any existing target tag")
	rename.RequestBody = apiwire.JSONRequestBodyFor[RenamePersonCategoryRequest](api)
	rename.Responses = apiwire.JSONResponsesFor[PersonCategoryChangeResponse](api)
	apiwire.AddErrorResponses(api, rename.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, rename, resolve.bind((*Handler).handleRenamePersonCategory))

	remove := apiwire.NewOperation("deletePersonCategory", http.MethodPost, "/people/categories/delete",
		"Remove a tag from everyone who has it")
	remove.RequestBody = apiwire.JSONRequestBodyFor[DeletePersonCategoryRequest](api)
	remove.Responses = apiwire.JSONResponsesFor[PersonCategoryChangeResponse](api)
	apiwire.AddErrorResponses(api, remove.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, remove, resolve.bind((*Handler).handleDeletePersonCategory))
}

func (s *Handler) personCategoryStore(w http.ResponseWriter) (PersonCategoryStore, bool) {
	catalog, ok := s.Store.(PersonCategoryStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "person_categories_unavailable", "Person tags are unavailable")
	}
	return catalog, ok
}

func (s *Handler) handleListPersonCategories(w http.ResponseWriter, r *http.Request) {
	catalog, ok := s.personCategoryStore(w)
	if !ok {
		return
	}
	tags, err := catalog.ListPersonCategorySummariesContext(r.Context())
	if err != nil {
		s.writePersonCategoryError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apiwire.WriteJSON(w, http.StatusOK, PersonCategoriesResponse{Categories: tags})
}

func (s *Handler) handleRenamePersonCategory(w http.ResponseWriter, r *http.Request) {
	catalog, ok := s.personCategoryStore(w)
	var body RenamePersonCategoryRequest
	if !ok || !DecodePersonRequest(w, r, &body) {
		return
	}
	n, err := catalog.RenamePersonCategoryContext(r.Context(), body.From, body.To)
	if err != nil {
		s.writePersonCategoryError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PersonCategoryChangeResponse{AffectedPeople: n})
}

func (s *Handler) handleDeletePersonCategory(w http.ResponseWriter, r *http.Request) {
	catalog, ok := s.personCategoryStore(w)
	var body DeletePersonCategoryRequest
	if !ok || !DecodePersonRequest(w, r, &body) {
		return
	}
	n, err := catalog.DeletePersonCategoryContext(r.Context(), body.Value)
	if err != nil {
		s.writePersonCategoryError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PersonCategoryChangeResponse{AffectedPeople: n})
}

func (s *Handler) writePersonCategoryError(w http.ResponseWriter, err error) {
	switch {
	case apiwire.WriteIfContextError(w, err):
	case errors.Is(err, store.ErrPersonCategoryEmpty), errors.Is(err, store.ErrInvalidPersonCategoryText):
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_category", err.Error())
	case errors.Is(err, store.ErrPersonCategoryNotFound):
		apiwire.WriteError(w, http.StatusNotFound, "person_category_not_found", err.Error())
	default:
		s.Logger.Error("person category operation failed", "error", err)
		apiwire.WriteError(w, http.StatusInternalServerError, "person_category_failed", "Person tag operation failed")
	}
}
