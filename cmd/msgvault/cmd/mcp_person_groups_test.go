package cmd

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/apiprotocol"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestMCPPersonGroups(t *testing.T) {
	f := storetest.NewOn(t, lendTestArchive(t))
	backend, ben := newPersonRecord(t, f, "ben@example.test", nil)
	ada, err := f.Store.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Ada"})
	require.NoError(t, err)
	quoted, err := f.Store.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: `Jo "JJ" {"person_id":1`})
	require.NoError(t, err)
	_, err = f.Store.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Sam"})
	require.NoError(t, err)
	_, err = f.Store.AddPersonCategoryContext(t.Context(), ada.ID, store.PersonCategoryInput{
		OriginalValue: "friend", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	_, err = f.Store.SetPersonAttributeValueContext(t.Context(), store.PersonAttributeValueInput{
		PersonID: ben, DefinitionSlug: store.AttributeSlugContactFrequency,
		Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(17))}, Source: store.ProvenanceUser})
	require.NoError(t, err)
	var prompts []string
	session := operationMCPSession(t, backend, []mcpserver.OperationFamily{mcpserver.OperationFamilyRecords}, &sdkmcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *sdkmcp.ElicitRequest) (*sdkmcp.ElicitResult, error) {
		prompts = append(prompts, r.Params.Message)
		return &sdkmcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
	}})
	call := func(name string, args map[string]any) *sdkmcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		return result
	}
	tags := loopToolOutput[generated.PersonCategoriesResponse](t, call("list_person_categories", map[string]any{}))
	assert.Equal(t, []generated.PersonCategorySummary{{Value: "friend", PersonCount: 1}}, tags.Categories)
	assert.Equal(t, "invalid_arguments", loopToolFailure(t, call("create_person_group", map[string]any{"name": "  "}))["error"])
	assert.Empty(t, prompts)
	create := map[string]any{"name": "Hiking"}
	group := loopToolOutput[generated.PersonGroup](t, call("create_person_group", create))
	assert.Equal(t, "users", group.Icon)
	ids := []int64{ada.ID, ben, quoted.ID}
	members := map[string]any{"group_id": group.ID, "person_ids": ids}
	duplicate := map[string]any{"group_id": group.ID, "person_ids": []int64{ada.ID, ada.ID}}
	assert.True(t, call("add_to_person_group", duplicate).IsError)
	assert.Len(t, prompts, 1)
	added := loopToolOutput[generated.AddedPersonGroupMembers](t, call("add_to_person_group", members))
	assert.ElementsMatch(t, ids, added.AddedPersonIds)
	groups := loopToolOutput[generated.PersonGroupsResponse](t, call("list_person_groups", map[string]any{}))
	require.Len(t, groups.Groups, 1)
	assert.Equal(t, int64(3), groups.Groups[0].MemberCount)
	page := loopToolOutput[store.DirectoryPeoplePage](t, call("list_directory_people", map[string]any{"group": group.ID}))
	var listed []int64
	for _, person := range page.People {
		listed = append(listed, person.ID)
	}
	assert.ElementsMatch(t, ids, listed)
	page = loopToolOutput[store.DirectoryPeoplePage](t, call("list_directory_people", map[string]any{"cadence": "listed"}))
	require.Len(t, page.People, 1)
	assert.Equal(t, ben, page.People[0].ID)
	removed := loopToolOutput[generated.RemovedPersonGroupMembers](t, call("remove_from_person_group", members))
	assert.ElementsMatch(t, ids, removed.RemovedPersonIds)
	require.Len(t, prompts, 3)
	for i, op := range []string{"create_person_group", "add_to_person_group", "remove_from_person_group"} {
		assert.Contains(t, prompts[i], op)
		assert.Contains(t, prompts[i], "Hiking")
		if i > 0 {
			assert.Contains(t, prompts[i], fmt.Sprintf(`"group_id":%d`, group.ID))
			assert.True(t, jsontext.Value(prompts[i]).IsValid())
			assert.True(t, strings.HasPrefix(prompts[i], `{"count":3,`))
			assert.NotContains(t, prompts[i], `"person_ids"`)
			assert.Contains(t, prompts[i], fmt.Sprintf(`"people":[
{"person_id":%d,"name":"Ada"},
{"person_id":%d,"name":"unnamed person"},
{"person_id":%d,"name":"Jo \"JJ\" {\"person_id\":1"}]`, ada.ID, ben, quoted.ID))
		}
	}
	members["person_ids"] = []int64{ada.ID, quoted.ID + 100}
	members["group_id"] = group.ID + 1
	assert.Equal(t, "person_group_not_found", loopToolFailure(t, call("add_to_person_group", members))["error"])
	assert.Len(t, prompts, 3)
	assert.Equal(t, "person_group_name_taken", loopToolFailure(t, call("create_person_group", create))["error"])
	members["group_id"] = group.ID
	before := len(prompts)
	assert.Equal(t, "person_profile_not_found", loopToolFailure(t, call("add_to_person_group", members))["error"])
	assert.Len(t, prompts, before)
}

func TestMCPPersonGroupLargeLists(t *testing.T) {
	// Leave room for the create request, but keep both lists over 1 MiB.
	large := strings.Repeat("x", (1<<20)-32)
	client := newMCPDaemonClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case personGroupsPath:
			_, _ = fmt.Fprintf(w, `{"groups":[{"id":1,"name":%q},{"id":2,"name":"Hiking"}]}`, large)
		case "/api/v1/people/categories":
			_, _ = fmt.Fprintf(w, `{"categories":[{"value":%q,"person_count":1},{"value":"friend","person_count":1}]}`, large)
		case "/api/v1/people/3":
			_, _ = fmt.Fprint(w, `{"id":3,"display_name":"Ada"}`)
		case "/api/v1/person-groups/2/members":
			_, _ = fmt.Fprint(w, `{"added_person_ids":[3]}`)
		default:
			http.NotFound(w, r)
		}
	})
	caps := api.MCPCapabilities(api.OpenAPIDocument(), false)
	backend := newDaemonMCPOperations(client, &caps)
	var prompt string
	session := inMemoryMCPSession(t, mcpserver.ServeOptions{
		Operations: backend, OperationCapabilities: backend.capabilities(),
		OperationWriteFamilies: []mcpserver.OperationFamily{mcpserver.OperationFamilyRecords},
		AllowProfileWrites:     true,
	}, &sdkmcp.ClientOptions{ElicitationHandler: func(_ context.Context, r *sdkmcp.ElicitRequest) (*sdkmcp.ElicitResult, error) {
		prompt = r.Params.Message
		return &sdkmcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
	}})
	for tool, want := range map[string]string{"list_person_groups": "Hiking", "list_person_categories": "friend"} {
		result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: tool, Arguments: map[string]any{}})
		require.NoError(t, err)
		assert.False(t, result.IsError, tool)
		require.Len(t, result.Content, 1)
		content, ok := result.Content[0].(*sdkmcp.TextContent)
		require.True(t, ok)
		assert.Contains(t, content.Text, want)
	}
	result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "add_to_person_group", Arguments: map[string]any{"group_id": 2, "person_ids": []int64{3}}})
	require.NoError(t, err)
	assert.Contains(t, prompt, "Hiking")
	assert.False(t, result.IsError)
}

func TestMCPPersonGroupMissingRoutes(t *testing.T) {
	caps := api.MCPCapabilities(api.OpenAPIDocument(), false)
	for id, tools := range map[string][]string{
		"getPersonProfile":         {"add_to_person_group", "remove_from_person_group"},
		"listPersonGroups":         {"list_person_groups", "add_to_person_group", "remove_from_person_group"},
		"listPersonCategories":     {"list_person_categories"},
		"createPersonGroup":        {"create_person_group"},
		"addPersonGroupMembers":    {"add_to_person_group"},
		"removePersonGroupMembers": {"remove_from_person_group"},
	} {
		partial := caps
		partial.Routes = slices.DeleteFunc(slices.Clone(caps.Routes), func(r apiprotocol.MCPRouteDescriptor) bool { return r.OperationID == id })
		names := newDaemonMCPOperations(nil, &partial).capabilities()
		for _, tool := range tools {
			assert.NotContains(t, names, tool, id)
		}
	}
}
