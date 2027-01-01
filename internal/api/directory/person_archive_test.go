package directory_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonArchiveHTTP(t *testing.T) {
	t.Parallel()
	require, assert := require.New(t), assert.New(t)
	srv, st := newOrganizationTestServerWithStore(t)
	p := storetest.MustPromotedPerson(t.Context(), t, st, "ada@example.com", "Ada")
	const base = "/api/v1/people"
	path := fmt.Sprintf("%s/%d/archive", base, p.ID)
	request := directoryRequester(t, srv)
	active := fmt.Sprintf(`{"person_id":%d,"archived":false,"archived_at":null}`, p.ID)
	assert.JSONEq(active, request(http.MethodGet, path, "", http.StatusOK))
	archived := request(http.MethodPut, path, `{"archived":true}`, http.StatusOK)
	var state store.PersonArchive
	require.NoError(json.Unmarshal([]byte(archived), &state))
	assert.Equal(p.ID, state.PersonID)
	assert.True(state.Archived)
	require.NotNil(state.ArchivedAt)
	request(http.MethodPut, path, `{}`, http.StatusBadRequest)
	request(http.MethodPut, base+"/9999/archive", `{"archived":true}`, http.StatusNotFound)
	request(http.MethodGet, base+"/directory?archived=all", "", http.StatusBadRequest)
	assert.JSONEq(archived, request(http.MethodGet, path, "", http.StatusOK))
	var page store.DirectoryPeoplePage
	require.NoError(json.Unmarshal([]byte(request(http.MethodGet, base+"/directory?archived=only", "", http.StatusOK)), &page))
	require.Len(page.People, 1)
	assert.Equal(state.ArchivedAt, page.People[0].ArchivedAt)
	// A no-op PUT still returns the full state, including the original date.
	_, err := st.DB().ExecContext(t.Context(), st.Rebind(
		"UPDATE person_archive SET archived_at = '2001-01-01 00:00:00' WHERE person_id = ?"), p.ID)
	require.NoError(err)
	pinned := request(http.MethodGet, path, "", http.StatusOK)
	assert.JSONEq(pinned, request(http.MethodPut, path, `{"archived":true}`, http.StatusOK))
	assert.JSONEq(active, request(http.MethodPut, path, `{"archived":false}`, http.StatusOK))
	batch := fmt.Sprintf(`{"person_ids":[%d,%d],"archived":true}`, p.ID, p.ID)
	assert.JSONEq(fmt.Sprintf(`{"changed_person_ids":[%d]}`, p.ID), request(http.MethodPost, base+"/archive", batch, http.StatusOK))
	// The required array must stay present and non-null on a no-op.
	assert.JSONEq(`{"changed_person_ids":[]}`, request(http.MethodPost, base+"/archive", batch, http.StatusOK))
	request(http.MethodPost, base+"/archive", `{"person_ids":[1]}`, http.StatusBadRequest)
}
