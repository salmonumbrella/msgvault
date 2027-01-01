package directory_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/store/askhistory"
)

func TestAskHistory(t *testing.T) {
	t.Parallel()
	srv, _ := newOrganizationTestServerWithStore(t)
	const ask = directory.PeoplePath + "/ask"
	const path = ask + "/history"
	request := func(method, url, body string, status int) []byte {
		t.Helper()
		w := organizationRequest(t, srv, method, url, []byte(body), "")
		require.Equal(t, status, w.Code, w.Body.String())
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		return w.Body.Bytes()
	}
	request(http.MethodPost, ask, `{"question":"Lisbon"}`, http.StatusOK)
	for _, body := range []string{`{"question":" ","result_count":0}`, `{"question":"Lisbon","result_count":-1}`, `{"question":"Lisbon"}`} {
		request(http.MethodPost, path, body, http.StatusBadRequest)
	}
	empty := func() {
		t.Helper()
		assert.JSONEq(t, `{"entries":[]}`, string(request(http.MethodGet, path, "", http.StatusOK)))
	}
	empty()
	save := func(body string) string {
		t.Helper()
		var entry askhistory.AskHistoryEntry
		require.NoError(t, json.Unmarshal(request(http.MethodPost, path, body, http.StatusOK), &entry))
		require.Positive(t, entry.ID)
		return path + "/" + strconv.FormatInt(entry.ID, 10)
	}
	first := save(`{"question":" Lisbon ","result_count":0}`)
	second := save(`{"question":"Tokyo","result_count":1}`)
	var pinned askhistory.AskHistoryEntry
	require.NoError(t, json.Unmarshal(request(http.MethodPatch, first, `{"pinned":true}`, http.StatusOK), &pinned))
	assert.True(t, pinned.Pinned)
	assert.Equal(t, "Lisbon", pinned.Question)
	request(http.MethodPatch, first, `{}`, http.StatusBadRequest)
	request(http.MethodDelete, path+"?id=42", "", http.StatusBadRequest)
	request(http.MethodDelete, path, `{"id":42}`, http.StatusBadRequest)
	var list directory.AskHistoryResponse
	require.NoError(t, json.Unmarshal(request(http.MethodGet, path, "", http.StatusOK), &list))
	require.Len(t, list.Entries, 2)
	assert.Contains(t, list.Entries, pinned)
	request(http.MethodDelete, second, "", http.StatusNoContent)
	request(http.MethodDelete, second, "", http.StatusNotFound)
	request(http.MethodPatch, second, `{"pinned":false}`, http.StatusNotFound)
	request(http.MethodDelete, path, "", http.StatusNoContent)
	empty()
}
