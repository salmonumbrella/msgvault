package api

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
)

func TestImportPeopleFile(t *testing.T) {
	srv, _ := newIdentityLinkTestServer(t)
	upload := func(url string, data []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	const list = "/api/v1/people/imports"
	const path = list + "?format=vcard&file_name=contacts.vcf"
	body := []byte("BEGIN:VCARD\nVERSION:3.0\nFN:Ada\nTEL:555-0100\nEND:VCARD\n")
	for _, tc := range []struct {
		url    string
		data   []byte
		status int
	}{
		{path, []byte("broken"), 400},
		{path + "&dry_run=maybe", body, 400},
		{path, make([]byte, contactfile.MaxImportBytes+1), 413},
		{path, []byte("BEGIN:VCARD\nVERSION:3.0\nEND:VCARD\n"), 422},
		{path + "&dry_run=true", body, 200},
	} {
		rec := upload(tc.url, tc.data)
		require.Equal(t, tc.status, rec.Code, rec.Body.String())
		if tc.status == 200 {
			assert.Contains(t, rec.Body.String(), `"status":"preview"`)
		}
	}
	get := personRequest(t, srv, http.MethodGet, list, nil, "")
	require.Equal(t, 200, get.Code, get.Body.String())
	var reports struct {
		Imports []store.PersonImport `json:"imports"`
	}
	require.NoError(t, json.Unmarshal(get.Body.Bytes(), &reports))
	assert.Empty(t, reports.Imports)
	rec := upload(path, body)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	var r store.PersonImport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
	assert.Equal(t, 1, r.Counts.Created)
	assert.Equal(t, "contacts.vcf", r.FileName)
	get = personRequest(t, srv, http.MethodGet, list, nil, "")
	require.NoError(t, json.Unmarshal(get.Body.Bytes(), &reports))
	require.Len(t, reports.Imports, 1)
	assert.Empty(t, reports.Imports[0].Entries)
	detail := personRequest(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/person-imports/%d", r.ID), nil, "")
	require.Equal(t, 200, detail.Code, detail.Body.String())
	assert.JSONEq(t, rec.Body.String(), detail.Body.String())
	assert.Contains(t, detail.Body.String(), "555-0100")
	assert.Equal(t, 404, personRequest(t, srv, http.MethodGet, "/api/v1/person-imports/999", nil, "").Code)
}

func TestPersonImportOwnerOnly(t *testing.T) {
	for _, op := range []string{"importPeopleFile", "listPersonImports", "getPersonImport"} {
		policy, found := operationPolicies[op]
		require.True(t, found, op)
		assert.Equal(t, OperationPolicy{}, policy, op)
	}
}
