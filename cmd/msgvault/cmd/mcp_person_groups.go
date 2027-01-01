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
	// Membership approval needs the group's current name.
	if has("listPersonGroups", http.MethodGet, personGroupsPath) {
		names = append(names, "list_person_groups")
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
	return readMCPOperationJSON[generated.PersonGroupsResponse](ctx, b.client, http.MethodGet, personGroupsPath, nil, http.StatusOK)
}

type groupMembersArguments struct {
	GroupID   int64   `json:"group_id"`
	PersonIDs []int64 `json:"person_ids"`
}

func parseGroupMembers(args map[string]any) (groupMembersArguments, bool) {
	input, err := decodeMCPOperationArguments[groupMembersArguments](args)
	if err != nil || !validLoopID(input.GroupID) || len(input.PersonIDs) < 1 || len(input.PersonIDs) > 500 {
		return input, false
	}
	seen := make(map[int64]bool, len(input.PersonIDs))
	for _, id := range input.PersonIDs {
		if !validLoopID(id) || seen[id] {
			return input, false
		}
		seen[id] = true
	}
	return input, true
}

func newGroupName(args map[string]any) string {
	name, _ := args["name"].(string)
	if len(args) != 1 {
		return ""
	}
	return strings.TrimSpace(name)
}

func (b *daemonMCPOperations) writePersonGroup(ctx context.Context, name string, args map[string]any) (*mcpserver.OperationResult, error) {
	if name == "create_person_group" {
		group := newGroupName(args)
		if group == "" {
			return operationFailure(invalidArguments, false), nil
		}
		return readMCPOperationJSON[generated.PersonGroup](ctx, b.client, http.MethodPost, personGroupsPath, &generated.CreatePersonGroupRequestOptions{Body: &generated.CreatePersonGroupBody{Name: group}}, http.StatusCreated)
	}
	input, ok := parseGroupMembers(args)
	if !ok {
		return operationFailure(invalidArguments, false), nil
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
		input, ok := parseGroupMembers(args)
		if !ok {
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
				disclosure["group_id"], disclosure["name"], disclosure["person_ids"] = group.ID, group.Name, input.PersonIDs
				break
			}
		}
		if disclosure["name"] == nil {
			return "", &mcpserver.OperationRefusalError{Code: "person_group_not_found"}
		}
	}
	data, err := json.Marshal(disclosure, json.Deterministic(true))
	return string(data), err
}
