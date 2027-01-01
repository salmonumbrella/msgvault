package directory_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func directoryRequester(t *testing.T, srv *api.Server) func(method, path, body string, status int) string {
	t.Helper()
	return func(method, path, body string, status int) string {
		t.Helper()
		response := organizationRequest(t, srv, method, path, []byte(body), "")
		require.Equal(t, status, response.Code, response.Body.String())
		return response.Body.String()
	}
}

func TestPersonGroupHTTP(t *testing.T) {
	t.Parallel()
	require, assert := require.New(t), assert.New(t)
	srv, st := newOrganizationTestServerWithStore(t)
	p := storetest.MustPromotedPerson(t.Context(), t, st, "ada@example.com", "Ada")
	const base = "/api/v1/person-groups"
	request := directoryRequester(t, srv)
	assert.JSONEq(`{"groups":[]}`, request(http.MethodGet, base, "", http.StatusOK))
	var group store.PersonGroup
	require.NoError(json.Unmarshal([]byte(request(http.MethodPost, base, `{"name":"Board"}`, http.StatusCreated)), &group))
	assert.Equal("users", group.Icon)
	path := fmt.Sprintf("%s/%d", base, group.ID)
	members := fmt.Sprintf(`{"person_ids":[%d]}`, p.ID)
	assert.JSONEq(fmt.Sprintf(`{"added_person_ids":[%d]}`, p.ID), request(http.MethodPost, path+"/members", members, http.StatusOK))
	assert.JSONEq(`{"added_person_ids":[]}`, request(http.MethodPost, path+"/members", members, http.StatusOK))
	updated := request(http.MethodPatch, path, `{"name":"Advisors","icon":"anchor"}`, http.StatusOK)
	var patch store.PersonGroup
	require.NoError(json.Unmarshal([]byte(updated), &patch))
	assert.Equal("Advisors", patch.Name)
	assert.Equal("anchor", patch.Icon)
	assert.Equal(1, patch.MemberCount)
	order := request(http.MethodPut, base+"/order", fmt.Sprintf(`{"group_ids":[%d]}`, group.ID), http.StatusOK)
	assert.JSONEq(order, request(http.MethodGet, base, "", http.StatusOK))
	assert.JSONEq(order, request(http.MethodGet, fmt.Sprintf("/api/v1/people/%d/groups", p.ID), "", http.StatusOK))
	assert.JSONEq(fmt.Sprintf(`{"removed_person_ids":[%d]}`, p.ID), request(http.MethodPost, path+"/members/remove", members, http.StatusOK))
	request(http.MethodDelete, path, "", http.StatusNoContent)
	assert.JSONEq(`{"groups":[]}`, request(http.MethodGet, base, "", http.StatusOK))
}

func TestPersonGroupHTTPErrors(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	group, err := st.CreatePersonGroupContext(t.Context(), "Board", "")
	require.NoError(t, err)
	const base = "/api/v1/person-groups"
	path := fmt.Sprintf("%s/%d", base, group.ID)
	for _, tc := range []struct {
		method, path, body string
		status             int
		code               string
	}{
		{http.MethodPost, base, `{"name":" board "}`, http.StatusConflict, "person_group_name_taken"},
		{http.MethodPatch, path, `{}`, http.StatusBadRequest, "invalid_person_group"},
		{http.MethodDelete, base + "/0", "", http.StatusBadRequest, "invalid_person_group"},
		{http.MethodDelete, base + "/9999", "", http.StatusNotFound, "person_group_not_found"},
		{http.MethodPost, path + "/members", `{"person_ids":[9999]}`, http.StatusNotFound, "person_profile_not_found"},
		{http.MethodGet, "/api/v1/people/9999/groups", "", http.StatusNotFound, "person_profile_not_found"},
		{http.MethodPost, path + "/members", `{"person_ids":[` + strings.Repeat("1,", 500) + `1]}`, http.StatusBadRequest, "too_many_people"},
	} {
		response := organizationRequest(t, srv, tc.method, tc.path, []byte(tc.body), "")
		assert.Equal(t, tc.status, response.Code, response.Body.String())
		assert.Contains(t, response.Body.String(), `"`+tc.code+`"`)
	}
}
