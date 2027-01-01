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
	srv, wrapped := newIdentityLinkTestServer(t)
	srv.rateLimiter.burst = 50
	upload := func(url string, data []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	const list = "/api/v1/people/imports"
	const path = list + "?format=vcard&file_name=contacts.vcf"
	// The prefix is a skipped vCard segment and makes the same bytes valid Google CSV.
	body := []byte("Name,Labels\nBEGIN:VCARD\nVERSION:3.0\nFN:Ada\nPRODID:Example\nBDAY:20000101\nTEL:555-0100\nEND:VCARD\n")
	for _, tc := range []struct {
		url    string
		data   []byte
		status int
	}{
		{path, []byte("broken"), 400},
		{path + "&dry_run=maybe", body, 400},
		{path, make([]byte, contactfile.MaxImportBytes+1), 413},
		{path, []byte("BEGIN:VCARD\nVERSION:3.0\nEND:VCARD\n"), 422},
		{path, body, 409},
	} {
		rec := upload(tc.url, tc.data)
		require.Equal(t, tc.status, rec.Code, rec.Body.String())
	}
	for _, tc := range []struct{ format, csv, want string }{
		{"linkedin_csv", "First Name,Last Name,E-mail 1 - Value\nAda,Example,ada@example.com", "LinkedIn Connections.csv"},
		{"google_csv", "First Name,Last Name,Email Address\nAda,Example,ada@example.com", "Google Contacts CSV"},
		{"google_csv", "First Name,Last Name,E-mail Address\nAda,Example,ada@example.com", "Google Contacts CSV"},
	} {
		for _, query := range []string{"&dry_run=true", "&preview_token=invalid"} {
			rec := upload(list+"?file_name=contacts.csv&format="+tc.format+query, []byte(tc.csv))
			assert.Equal(t, 400, rec.Code)
			assert.Contains(t, rec.Body.String(), "invalid_contact_file")
			assert.Contains(t, rec.Body.String(), tc.want)
		}
	}
	preview := upload(path+"&dry_run=true", body)
	require.Equal(t, 200, preview.Code)
	var plan store.PersonImport
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &plan))
	require.NotEmpty(t, plan.PreviewToken)
	assert.Equal(t, "preview", plan.Status)
	assert.ElementsMatch(t, []store.PersonImportLeftOut{
		{Kind: "birthday", Reason: "unsupported", Count: 1},
		{Kind: "phone", Reason: "value", Count: 1},
	}, plan.LeftOut)
	second := upload(path+"&dry_run=true", body)
	require.Equal(t, 200, second.Code)
	var next store.PersonImport
	require.NoError(t, json.Unmarshal(second.Body.Bytes(), &next))
	require.NotEmpty(t, next.PreviewToken)
	assert.NotEqual(t, plan.PreviewToken, next.PreviewToken)
	save := path + "&preview_token=" + plan.PreviewToken
	malformed := upload(save+"&dry_run=%ZZ", body)
	require.Equal(t, 400, malformed.Code, malformed.Body.String())
	assert.Contains(t, malformed.Body.String(), "invalid_contact_file")
	wrong := upload(save, bytes.ReplaceAll(body, []byte("Ada"), []byte("Ben")))
	assert.Equal(t, 409, wrong.Code)
	assert.Contains(t, wrong.Body.String(), "contact_import_preview_required")
	for _, url := range []string{
		list + "?format=google_csv&file_name=contacts.csv&preview_token=" + plan.PreviewToken,
		save + "&preview_token=" + plan.PreviewToken,
		save + "x",
	} {
		rec := upload(url, body)
		assert.Equal(t, 409, rec.Code)
		assert.Contains(t, rec.Body.String(), "contact_import_preview_required")
	}
	get := personRequest(t, srv, http.MethodGet, list, nil, "")
	require.Equal(t, 200, get.Code, get.Body.String())
	var reports struct {
		Imports []store.PersonImport `json:"imports"`
	}
	require.NoError(t, json.Unmarshal(get.Body.Bytes(), &reports))
	assert.Empty(t, reports.Imports)
	assert.Zero(t, wrapped.refreshCalls)
	rec := upload(save, body)
	assert.Equal(t, 1, wrapped.refreshCalls)
	require.Equal(t, 201, rec.Code, rec.Body.String())
	var r store.PersonImport
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &r))
	assert.Equal(t, 1, r.Counts.Created)
	assert.Equal(t, plan.LeftOut, r.LeftOut)
	assert.Equal(t, "contacts.vcf", r.FileName)
	require.NotEmpty(t, r.Entries)
	replay := upload(save, body)
	require.Equal(t, 201, replay.Code)
	assert.JSONEq(t, rec.Body.String(), replay.Body.String())
	get = personRequest(t, srv, http.MethodGet, list, nil, "")
	require.NoError(t, json.Unmarshal(get.Body.Bytes(), &reports))
	assert.Len(t, reports.Imports, 1)
	fresh := upload(path+"&preview_token="+next.PreviewToken, body)
	require.Equal(t, 201, fresh.Code)
	var matched store.PersonImport
	require.NoError(t, json.Unmarshal(fresh.Body.Bytes(), &matched))
	assert.NotEqual(t, r.ID, matched.ID)
	assert.Equal(t, 1, matched.Counts.Matched)
	assert.Zero(t, matched.Counts.Created)
	detail := personRequest(t, srv, http.MethodGet, fmt.Sprintf("/api/v1/person-imports/%d", r.ID), nil, "")
	require.Equal(t, 200, detail.Code, detail.Body.String())
	assert.JSONEq(t, rec.Body.String(), detail.Body.String())
	assert.Empty(t, r.PreviewToken)
	assert.Equal(t, 404, personRequest(t, srv, http.MethodGet, "/api/v1/person-imports/999", nil, "").Code)
}
