package cmd

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strings"

	"go.kenn.io/msgvault/internal/apiprotocol"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/pkg/client/generated"
)

const (
	personGroupsPath       = "/api/v1/person-groups"
	personGroupMembersPath = personGroupsPath + "/{group_id}/members"
)

func personGroupCapabilities(has mcpRouteCheck, caps *apiprotocol.MCPCapabilities) []string {
	var names []string
	if has("listPersonCategories", http.MethodGet, "/api/v1/people/categories") {
		names = append(names, "list_person_categories")
	}
	if has("createPersonGroup", http.MethodPost, personGroupsPath) && mcpRequestPropertiesPresent(caps, "createPersonGroup", "name") {
		names = append(names, "create_person_group")
	}
	if has("listPersonGroups", http.MethodGet, personGroupsPath) {
		names = append(names, "list_person_groups")
		// Membership approval needs both the group and person names.
		if !has("getPersonProfile", http.MethodGet, "/api/v1/people/{id}") {
			return names
		}
		if has("addPersonGroupMembers", http.MethodPost, personGroupMembersPath) && mcpRequestPropertiesPresent(caps, "addPersonGroupMembers", "person_ids") {
			names = append(names, "add_to_person_group")
		}
		if has("removePersonGroupMembers", http.MethodPost, personGroupMembersPath+"/remove") && mcpRequestPropertiesPresent(caps, "removePersonGroupMembers", "person_ids") {
			names = append(names, "remove_from_person_group")
		}
	}
	return names
}

func (b *daemonMCPOperations) listPersonGroups(ctx context.Context) (*mcpserver.OperationResult, error) {
	return readMCPArchivePageJSON[generated.PersonGroupsResponse](ctx, b.client, personGroupsPath, nil, nil)
}

type groupMembersArguments struct {
	GroupID   int64   `json:"group_id"`
	PersonIDs []int64 `json:"person_ids"`
}

func newGroupName(args map[string]any) string {
	name, _ := args["name"].(string)
	return strings.TrimSpace(name)
}

func (b *daemonMCPOperations) writePersonGroup(ctx context.Context, name string, args map[string]any) (*mcpserver.OperationResult, error) {
	if name == "create_person_group" {
		group := newGroupName(args)
		return readMCPOperationJSON[generated.PersonGroup](ctx, b.client, http.MethodPost, personGroupsPath, &generated.CreatePersonGroupRequestOptions{Body: &generated.CreatePersonGroupBody{Name: group}}, http.StatusCreated)
	}
	input, err := decodeMCPOperationArguments[groupMembersArguments](args)
	if err != nil {
		return operationFailure(invalidArguments, false), nil //nolint:nilerr // Invalid arguments become a fixed structured tool refusal.
	}
	body := &generated.PersonGroupMembersRequest{PersonIds: input.PersonIDs}
	if name == "add_to_person_group" {
		return readMCPOperationJSON[generated.AddedPersonGroupMembers](ctx, b.client, http.MethodPost, personGroupMembersPath, &generated.AddPersonGroupMembersRequestOptions{PathParams: &generated.AddPersonGroupMembersPath{GroupID: input.GroupID}, Body: body}, http.StatusOK)
	}
	return readMCPOperationJSON[generated.RemovedPersonGroupMembers](ctx, b.client, http.MethodPost, personGroupMembersPath+"/remove", &generated.RemovePersonGroupMembersRequestOptions{PathParams: &generated.RemovePersonGroupMembersPath{GroupID: input.GroupID}, Body: body}, http.StatusOK)
}

func (b *daemonMCPOperations) personGroupDisclosure(ctx context.Context, name string, args map[string]any) (string, error) {
	disclosure := map[string]any{"operation": name}
	if name == "create_person_group" {
		group := newGroupName(args)
		if group == "" {
			return "", &mcpserver.OperationRefusalError{Code: invalidArguments}
		}
		disclosure["name"] = group
	} else {
		input, err := decodeMCPOperationArguments[groupMembersArguments](args)
		if err != nil {
			return "", &mcpserver.OperationRefusalError{Code: invalidArguments}
		}
		result, err := b.listPersonGroups(ctx)
		if err != nil || result.IsError {
			return "", operationContextRefusal(result)
		}
		groups, ok := result.Output.(generated.PersonGroupsResponse)
		if !ok {
			return "", &mcpserver.OperationRefusalError{Code: operationContextUnavailable}
		}
		for _, group := range groups.Groups {
			if group.ID == input.GroupID {
				disclosure["group_id"], disclosure["name"] = group.ID, group.Name
				break
			}
		}
		if disclosure["name"] == nil {
			return "", &mcpserver.OperationRefusalError{Code: "person_group_not_found"}
		}
		type member struct {
			PersonID int64  `json:"person_id"`
			Name     string `json:"name"`
		}
		people := make([]member, 0, len(input.PersonIDs))
		for _, id := range input.PersonIDs {
			person, err := b.relationshipParty(ctx, id, "")
			if err != nil {
				return "", err
			}
			people = append(people, member{PersonID: id, Name: person.Name})
		}
		disclosure["count"], disclosure["people"] = len(people), people
	}
	data, err := json.Marshal(disclosure, json.Deterministic(true))
	// Start each person on a new line. JSON escapes quotes inside names.
	const start = `{"person_id":`
	return strings.ReplaceAll(string(data), start, "\n"+start), err
}
