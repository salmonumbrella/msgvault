package api

import (
	"bytes"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/attachmentstore"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/contactfile"
	msgexport "go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/packcatalog"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/vcard"
)

func TestImportPeopleFile(t *testing.T) {
	srv, wrapped := newIdentityLinkTestServer(t)
	srv.rateLimiter.burst = 50
	upload := contactUploader(t, srv)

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

func contactUploader(t *testing.T, srv *Server) func(string, []byte) *httptest.ResponseRecorder {
	t.Helper()
	return func(url string, data []byte) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, url, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/octet-stream")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
}

const attachmentImportPath = "/api/v1/people/imports/from-attachment"

func TestPersonImportAttachment(t *testing.T) {
	f := storetest.New(t)
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	blobs := map[string][]byte{}
	srv := NewServerWithOptions(ServerOptions{Config: cfg, Store: f.Store, BlobStore: packedFileBlobStore{blobs: blobs}, Logger: testLogger()})
	srv.rateLimiter.burst = 50
	post := func(id int64, apply bool, token string, status int) store.PersonImport {
		t.Helper()
		body := fmt.Sprintf(`{"attachment_id":%d,"apply":%t,"preview_token":%q}`, id, apply, token)
		rec := personRequest(t, srv, http.MethodPost, attachmentImportPath, []byte(body), "")
		require.Equal(t, status, rec.Code, rec.Body.String())
		var report store.PersonImport
		if status == 409 {
			assert.Contains(t, rec.Body.String(), "contact_import_preview_required")
		} else {
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &report))
		}
		return report
	}
	const card = "BEGIN:VCARD\nVERSION:3.0\nFN:Ada Example\nEMAIL:ada@example.com\nEND:VCARD\n"
	attach := func(msg int64, data string) int64 {
		hash := vcard.ContentHash([]byte(data))
		blobs[hash] = []byte(data)
		require.NoError(t, f.Store.UpsertAttachmentRecord(t.Context(), msg, store.AttachmentWrite{
			SourcePartKey: "part-1", ContentHash: hash, Size: int64(len(data)), MIMEType: "text/vcard",
		}))
		return apiSingleAttachmentID(t, f, msg)
	}
	msg := f.CreateMessage("ada")
	id := attach(msg, card)
	otherMsg := f.CreateMessage("forward")
	other := attach(otherMsg, card)
	preview := post(id, false, "", 200)
	require.NotEmpty(t, preview.PreviewToken)
	assert.Equal(t, 1, preview.Counts.Created)
	require.Len(t, preview.Entries, 1)
	assert.Equal(t, "Ada Example", preview.Entries[0].Name)
	upload := contactUploader(t, srv)("/api/v1/people/imports?format=vcard&file_name=ada.vcf&dry_run=true", []byte(card))
	require.Equal(t, 200, upload.Code, upload.Body.String())
	var plan store.PersonImport
	require.NoError(t, json.Unmarshal(upload.Body.Bytes(), &plan))
	require.NotEmpty(t, plan.PreviewToken)
	post(id, true, "", 409)
	post(id, true, plan.PreviewToken, 409)
	post(other, true, preview.PreviewToken, 409)
	token := post(other, false, "", 200).PreviewToken
	require.Equal(t, other, attach(otherMsg, strings.ReplaceAll(card, "Ada", "Bea")))
	post(other, true, token, 409)
	for _, table := range []string{"persons", "participants", "person_imports"} {
		var n int
		require.NoError(t, f.Store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM "+table).Scan(&n))
		assert.Zero(t, n, table)
	}
	saved := post(id, true, preview.PreviewToken, 201)
	assert.Equal(t, &msg, saved.MessageID)
	assert.Equal(t, "contact.vcf", saved.FileName)
	assert.Equal(t, 1, saved.Counts.Created)
	assert.Equal(t, saved, post(id, true, preview.PreviewToken, 201))
	matched := post(id, false, "", 200)
	assert.Equal(t, 1, matched.Counts.Matched)
	require.Len(t, matched.Entries, 1)
	assert.Equal(t, "Ada Example", matched.Entries[0].Name)
}

func TestPersonImportAttachmentContent(t *testing.T) {
	f := storetest.New(t)
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	blobs := map[string][]byte{}
	srv := NewServerWithOptions(ServerOptions{Config: cfg, Store: f.Store, BlobStore: packedFileBlobStore{blobs: blobs}, Logger: testLogger()})
	srv.rateLimiter.burst = 50
	require.NoError(t, os.MkdirAll(cfg.AttachmentsDir(), 0o755))
	const card = "BEGIN:VCARD\nVERSION:3.0\nFN:Ada Example\nEND:VCARD\n"
	const unnamed = "BEGIN:VCARD\nVERSION:3.0\nEND:VCARD\n"
	const large = contactfile.MaxImportBytes + 1
	for _, tc := range []struct {
		name, data, path string
		size, status     int
		want             string
	}{
		{"missing", card, "", 0, 404, "file_content_unavailable"},
		{"link", card, "https://example.com/contact.vcf", 0, 404, "file_content_unavailable"},
		{"loose", card, "local.vcf", len(card), 200, "Ada Example"},
		{"packed", card, "", len(card), 200, "Ada Example"},
		{"pdf", "%PDF-1.7", "", 0, 422, "This file has no contacts."},
		{"unnamed", strings.Repeat(unnamed, 20), "", 0, 422, "contact_file_empty"},
		{"unnamed over limit", strings.Repeat(unnamed, 21), "", 0, 413, "too_many_contacts"},
		{"overstated", card, "", large, 413, "contact_file_too_large"},
		{"understated", strings.Repeat("x", large+1), "", 1, 413, "contact_file_too_large"},
		{"uppercase", card, "", len(card), 200, "Ada Example"},
		{"twenty", strings.Repeat(card, 20), "", 0, 200, "Ada Example"},
		{"twenty-one", strings.Repeat(card, 20) + unnamed, "", 0, 413, "too_many_contacts"},
		{"corrupt", card, "", 0, 500, "saved hash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg := f.CreateMessage(tc.name)
			data := []byte(tc.data)
			hash := vcard.ContentHash(data)
			server := srv
			if tc.name == "uppercase" {
				hash = strings.ToUpper(hash)
			}
			require.NoError(t, f.Store.UpsertAttachment(t.Context(), msg, "card.vcf", "text/vcard", tc.path, hash, tc.size))
			switch tc.name {
			case "understated", "uppercase":
				path, err := msgexport.StoragePath(cfg.AttachmentsDir(), strings.ToLower(hash))
				require.NoError(t, err)
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
				require.NoError(t, os.WriteFile(path, data, 0o600))
				bs, err := attachmentstore.New(packcatalog.New(f.Store), cfg.AttachmentsDir())
				require.NoError(t, err)
				t.Cleanup(func() { assert.NoError(t, bs.Close()) })
				server = NewServerWithOptions(ServerOptions{Config: cfg, Store: f.Store, BlobStore: bs, Logger: testLogger()})
			case "loose":
				require.NoError(t, os.WriteFile(filepath.Join(cfg.AttachmentsDir(), tc.path), data, 0o600))
			case "missing", "overstated":
				delete(blobs, hash)
			case "corrupt":
				blobs[hash] = []byte("not a card")
			default:
				blobs[hash] = data
			}
			body := fmt.Sprintf(`{"attachment_id":%d}`, apiSingleAttachmentID(t, f, msg))
			rec := personRequest(t, server, http.MethodPost, attachmentImportPath, []byte(body), "")
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			assert.Contains(t, rec.Body.String(), tc.want)
		})
	}
	for body, status := range map[string]int{`{"attachment_id":99999}`: 404, `{"attachment_id":0}`: 400, `{"attachment_id":1,"extra":true}`: 400} {
		assert.Equal(t, status, personRequest(t, srv, http.MethodPost, attachmentImportPath, []byte(body), "").Code)
	}
}

func TestPersonImportAttachmentOwnerOnly(t *testing.T) {
	srv, reg := newAgentTokenTestServer(t)
	t.Cleanup(reg.Close)
	src := agentgrant.SourceRef{ID: 1, Type: "imap", Identifier: "alice@example.com"}
	_, token, _, err := reg.Issue("reader", []agentgrant.Permission{agentgrant.PermissionAttachmentRead}, []agentgrant.SourceRef{src}, time.Time{})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, attachmentImportPath, strings.NewReader(`{"attachment_id":1}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(apiprotocol.AgentTokenHeader, token)
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	// Owner-only operations return 401 to delegated callers (see TestDelegatedOperationAllowlistIsClosed).
	assert.Equal(t, http.StatusUnauthorized, rec.Code, rec.Body.String())
}
