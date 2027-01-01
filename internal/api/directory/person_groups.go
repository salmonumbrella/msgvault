package directory

import (
	"context"
	"errors"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/store"
)

type PersonGroupStore interface {
	ListPersonGroupsContext(ctx context.Context) ([]store.PersonGroup, error)
	CreatePersonGroupContext(ctx context.Context, name, icon string) (*store.PersonGroup, error)
	ReorderPersonGroupsContext(ctx context.Context, groupIDs []int64) ([]store.PersonGroup, error)
	PatchPersonGroupContext(ctx context.Context, groupID int64, name, icon *string) (*store.PersonGroup, error)
	DeletePersonGroupContext(ctx context.Context, groupID int64) error
	AddPersonGroupMembersContext(ctx context.Context, groupID int64, personIDs []int64) ([]int64, error)
	RemovePersonGroupMembersContext(ctx context.Context, groupID int64, personIDs []int64) ([]int64, error)
	ListPersonGroupsForPersonContext(ctx context.Context, personID int64) ([]store.PersonGroup, error)
}

var _ PersonGroupStore = (*store.Store)(nil)

type CreatePersonGroupRequest struct {
	Name string `json:"name"`
	Icon string `json:"icon,omitempty"`
}

type PatchPersonGroupRequest struct {
	Name *string `json:"name,omitempty"`
	Icon *string `json:"icon,omitempty"`
}

type ReorderPersonGroupsRequest struct {
	GroupIDs []int64 `json:"group_ids"`
}

type PersonGroupMembersRequest struct {
	PersonIDs []int64 `json:"person_ids" minItems:"1" maxItems:"500"`
}

type PersonGroupsResponse struct {
	Groups []store.PersonGroup `json:"groups"`
}

type AddedPersonGroupMembers struct {
	AddedPersonIDs []int64 `json:"added_person_ids"`
}

type RemovedPersonGroupMembers struct {
	RemovedPersonIDs []int64 `json:"removed_person_ids"`
}

func (resolve Routes) RegisterPersonGroupRoutes(api huma.API) {
	list := apiwire.NewOperation("listPersonGroups", http.MethodGet, "/person-groups", "List person groups")
	list.Responses = apiwire.JSONResponsesFor[PersonGroupsResponse](api)
	apiwire.AddErrorResponses(api, list.Responses, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, list, resolve.bind((*Handler).handleListPersonGroups))

	create := apiwire.NewOperation("createPersonGroup", http.MethodPost, "/person-groups", "Create a person group")
	create.RequestBody = apiwire.JSONRequestBodyFor[CreatePersonGroupRequest](api)
	create.Responses = apiwire.JSONResponsesFor[store.PersonGroup](api, http.StatusCreated)
	apiwire.AddErrorResponses(api, create.Responses, http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, create, resolve.bind((*Handler).handleCreatePersonGroup))

	order := apiwire.NewOperation("reorderPersonGroups", http.MethodPut, "/person-groups/order", "Reorder all person groups")
	order.RequestBody = apiwire.JSONRequestBodyFor[ReorderPersonGroupsRequest](api)
	order.Responses = apiwire.JSONResponsesFor[PersonGroupsResponse](api)
	apiwire.AddErrorResponses(api, order.Responses, http.StatusBadRequest, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, order, resolve.bind((*Handler).handleReorderPersonGroups))

	patch := apiwire.NewOperation("patchPersonGroup", http.MethodPatch, "/person-groups/{group_id}", "Update a person group")
	addPositiveInt64PathParameter(&patch, "group_id", "Person group ID")
	patch.RequestBody = apiwire.JSONRequestBodyFor[PatchPersonGroupRequest](api)
	patch.Responses = apiwire.JSONResponsesFor[store.PersonGroup](api)
	apiwire.AddErrorResponses(api, patch.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, patch, resolve.bind((*Handler).handlePatchPersonGroup))

	remove := apiwire.NewOperation("deletePersonGroup", http.MethodDelete, "/person-groups/{group_id}", "Delete a person group")
	addPositiveInt64PathParameter(&remove, "group_id", "Person group ID")
	remove.Responses = apiwire.RawHumaResponses(http.StatusNoContent)
	apiwire.AddErrorResponses(api, remove.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, remove, resolve.bind((*Handler).handleDeletePersonGroup))

	addMembers := apiwire.NewOperation("addPersonGroupMembers", http.MethodPost, "/person-groups/{group_id}/members", "Add people to a group")
	addPositiveInt64PathParameter(&addMembers, "group_id", "Person group ID")
	addMembers.RequestBody = apiwire.JSONRequestBodyFor[PersonGroupMembersRequest](api)
	addMembers.Responses = apiwire.JSONResponsesFor[AddedPersonGroupMembers](api)
	apiwire.AddErrorResponses(api, addMembers.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, addMembers, resolve.bind((*Handler).handleAddPersonGroupMembers))

	removeMembers := apiwire.NewOperation("removePersonGroupMembers", http.MethodPost, "/person-groups/{group_id}/members/remove", "Remove people from a group")
	addPositiveInt64PathParameter(&removeMembers, "group_id", "Person group ID")
	removeMembers.RequestBody = apiwire.JSONRequestBodyFor[PersonGroupMembersRequest](api)
	removeMembers.Responses = apiwire.JSONResponsesFor[RemovedPersonGroupMembers](api)
	apiwire.AddErrorResponses(api, removeMembers.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, removeMembers, resolve.bind((*Handler).handleRemovePersonGroupMembers))

	forPerson := apiwire.NewOperation("listPersonGroupsForPerson", http.MethodGet, "/people/{id}/groups", "List a person's groups")
	AddPersonIDParameter(&forPerson)
	forPerson.Responses = apiwire.JSONResponsesFor[PersonGroupsResponse](api)
	apiwire.AddErrorResponses(api, forPerson.Responses, http.StatusBadRequest, http.StatusNotFound, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, forPerson, resolve.bind((*Handler).handleListPersonGroupsForPerson))
}

func (s *Handler) personGroupStore(w http.ResponseWriter) (PersonGroupStore, bool) {
	w.Header().Set("Cache-Control", "no-store")
	groups, ok := s.Store.(PersonGroupStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "person_groups_unavailable", "Person groups are unavailable")
	}
	return groups, ok
}

func (s *Handler) writePersonGroupError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrPersonGroupNotFound):
		apiwire.WriteError(w, http.StatusNotFound, "person_group_not_found", err.Error())
	case errors.Is(err, store.ErrPersonGroupNameTaken):
		apiwire.WriteError(w, http.StatusConflict, "person_group_name_taken", err.Error())
	case errors.Is(err, store.ErrInvalidPersonGroup):
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_person_group", err.Error())
	case errors.Is(err, store.ErrTooManyPeople):
		apiwire.WriteError(w, http.StatusBadRequest, "too_many_people", err.Error())
	default:
		s.writePersonError(w, err)
	}
}

func (s *Handler) handleListPersonGroups(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}

	result, err := groups.ListPersonGroupsContext(r.Context())
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PersonGroupsResponse{Groups: result})
}

func (s *Handler) handleCreatePersonGroup(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}

	var req CreatePersonGroupRequest
	if !DecodePersonRequest(w, r, &req) {
		return
	}
	result, err := groups.CreatePersonGroupContext(r.Context(), req.Name, req.Icon)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusCreated, result)
}

func (s *Handler) handleReorderPersonGroups(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}

	var req ReorderPersonGroupsRequest
	if !DecodePersonRequest(w, r, &req) {
		return
	}
	result, err := groups.ReorderPersonGroupsContext(r.Context(), req.GroupIDs)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PersonGroupsResponse{Groups: result})
}

func (s *Handler) handlePatchPersonGroup(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}
	id, ok := personMergePositivePathID(w, r, "group_id", "invalid_person_group", "Group ID")
	if !ok {
		return
	}
	var req PatchPersonGroupRequest
	if !DecodePersonRequest(w, r, &req) {
		return
	}
	result, err := groups.PatchPersonGroupContext(r.Context(), id, req.Name, req.Icon)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, result)
}

func (s *Handler) handleDeletePersonGroup(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}
	id, ok := personMergePositivePathID(w, r, "group_id", "invalid_person_group", "Group ID")
	if !ok {
		return
	}

	err := groups.DeletePersonGroupContext(r.Context(), id)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Handler) handleAddPersonGroupMembers(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}
	id, ok := personMergePositivePathID(w, r, "group_id", "invalid_person_group", "Group ID")
	if !ok {
		return
	}
	var req PersonGroupMembersRequest
	if !DecodePersonRequest(w, r, &req) {
		return
	}
	result, err := groups.AddPersonGroupMembersContext(r.Context(), id, req.PersonIDs)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, AddedPersonGroupMembers{AddedPersonIDs: result})
}

func (s *Handler) handleRemovePersonGroupMembers(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}
	id, ok := personMergePositivePathID(w, r, "group_id", "invalid_person_group", "Group ID")
	if !ok {
		return
	}
	var req PersonGroupMembersRequest
	if !DecodePersonRequest(w, r, &req) {
		return
	}
	result, err := groups.RemovePersonGroupMembersContext(r.Context(), id, req.PersonIDs)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, RemovedPersonGroupMembers{RemovedPersonIDs: result})
}

func (s *Handler) handleListPersonGroupsForPerson(w http.ResponseWriter, r *http.Request) {
	groups, ok := s.personGroupStore(w)
	if !ok {
		return
	}
	id, ok := PersonProfileID(w, r)
	if !ok {
		return
	}

	result, err := groups.ListPersonGroupsForPersonContext(r.Context(), id)
	if err != nil {
		s.writePersonGroupError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusOK, PersonGroupsResponse{Groups: result})
}
