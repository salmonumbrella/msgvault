package directory

import (
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

type PersonImportStore interface {
	ImportPeopleContext(ctx context.Context, input store.PersonImportInput, preview bool) (*store.PersonImport, error)
	ListPersonImportsContext(ctx context.Context) ([]store.PersonImport, error)
	GetPersonImportContext(ctx context.Context, id int64) (*store.PersonImport, error)
}

type PersonImportsResponse struct {
	Imports []store.PersonImport `json:"imports"`
}

type PersonImportAttachmentRequest struct {
	AttachmentID int64  `json:"attachment_id" minimum:"1"`
	Apply        bool   `json:"apply,omitzero"`
	PreviewToken string `json:"preview_token,omitzero"`
}

func (resolve Routes) RegisterPersonImportRoutes(api huma.API) {
	op := apiwire.NewOperation("importPeopleFile", http.MethodPost, "/people/imports", "Import or preview a local contacts file")
	op.Parameters = []*huma.Param{
		{Name: "format", In: "query", Required: true, Schema: &huma.Schema{Type: huma.TypeString, Enum: []any{"vcard", "google_csv", "linkedin_csv", "facebook_json"}}},
		{Name: "file_name", In: "query", Required: true, Schema: &huma.Schema{Type: huma.TypeString}},
		{Name: "preview_token", In: "query", Schema: &huma.Schema{Type: huma.TypeString}},
		{Name: "dry_run", In: "query", Schema: &huma.Schema{Type: huma.TypeBoolean}},
	}
	op.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
		"application/octet-stream": {Schema: &huma.Schema{Type: huma.TypeString, Format: "binary"}},
	}}
	op.Responses = apiwire.JSONResponsesFor[store.PersonImport](api, http.StatusCreated, http.StatusOK)
	apiwire.AddErrorResponses(api, op.Responses, 400, 409, 413, 422, 500, 503)
	apiwire.RegisterRawRoute(api, op, resolve.bind((*Handler).handlePersonImports))

	attachment := apiwire.NewOperation("importPeopleAttachment", http.MethodPost, "/people/imports/from-attachment", "Preview or save contacts from a stored vCard")
	attachment.RequestBody = apiwire.JSONRequestBodyFor[PersonImportAttachmentRequest](api)
	attachment.Responses = apiwire.JSONResponsesFor[store.PersonImport](api, http.StatusOK, http.StatusCreated)
	apiwire.AddErrorResponses(api, attachment.Responses, 400, 403, 404, 409, 413, 422, 500, 503)
	apiwire.RegisterRawRoute(api, attachment, resolve.bind((*Handler).importPeopleAttachment))

	list := apiwire.NewOperation("listPersonImports", http.MethodGet, "/people/imports", "List the 20 newest contact file imports")
	list.Responses = apiwire.JSONResponsesFor[PersonImportsResponse](api, http.StatusOK)
	apiwire.AddErrorResponses(api, list.Responses, 500, 503)
	apiwire.RegisterRawRoute(api, list, resolve.bind((*Handler).handlePersonImports))

	get := apiwire.NewOperation("getPersonImport", http.MethodGet, "/person-imports/{id}", "Read a contact file import report")
	addPositiveInt64PathParameter(&get, "id", "Import ID")
	get.Responses = apiwire.JSONResponsesFor[store.PersonImport](api, http.StatusOK)
	apiwire.AddErrorResponses(api, get.Responses, 400, 404, 500, 503)
	apiwire.RegisterRawRoute(api, get, resolve.bind((*Handler).handlePersonImports))
}

func (s *Handler) handlePersonImports(w http.ResponseWriter, r *http.Request) {
	st, ok := s.Store.(PersonImportStore)
	if !ok {
		apiwire.WriteError(w, 503, "person_imports_unavailable", "Person imports are unavailable")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.Method == http.MethodPost {
		s.importPeopleFile(w, r, st)
		return
	}
	if r.PathValue("id") == "" {
		reports, err := st.ListPersonImportsContext(r.Context())
		if err != nil {
			s.writePersonError(w, err)
			return
		}
		apiwire.WriteJSON(w, 200, PersonImportsResponse{Imports: reports})
		return
	}
	id, ok := personMergePositivePathID(w, r, "id", "invalid_import_id", "Import ID")
	if !ok {
		return
	}
	report, err := st.GetPersonImportContext(r.Context(), id)
	if errors.Is(err, sql.ErrNoRows) {
		apiwire.WriteError(w, 404, "person_import_not_found", "Import not found")
		return
	}
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	apiwire.WriteJSON(w, 200, report)
}

var importPreviewKey = sync.OnceValue(func() []byte { return []byte(rand.Text()) })

func (s *Handler) importPeopleFile(w http.ResponseWriter, r *http.Request, st PersonImportStore) {
	q, queryErr := url.ParseQuery(r.URL.RawQuery)
	name := strings.TrimSpace(q.Get("file_name"))
	preview, err := strconv.ParseBool(q.Get("dry_run")) // false when absent
	if queryErr != nil || (q.Has("dry_run") && (err != nil || len(q["dry_run"]) != 1)) {
		apiwire.WriteError(w, 400, "invalid_contact_file", "Invalid dry_run parameter")
		return
	}
	if name == "" || strings.ContainsRune(name, 0) || len(q["file_name"]) != 1 || len(q["format"]) != 1 {
		apiwire.WriteError(w, 400, "invalid_contact_file", "Provide format and file_name")
		return
	}
	input, err := contactfile.Parse(r.Context(), q.Get("format"), r.Body)
	switch {
	case errors.Is(err, contactfile.ErrTooLarge), errors.Is(err, contactfile.ErrTooManyEntries):
		apiwire.WriteError(w, 413, "contact_file_too_large", err.Error())
		return
	case errors.Is(err, contactfile.ErrNoEntries):
		apiwire.WriteError(w, 422, "contact_file_empty", err.Error())
		return
	case err != nil:
		apiwire.WriteError(w, 400, "invalid_contact_file", err.Error())
		return
	}
	input.FileName = filepath.Base(name)
	var token string
	if len(q["preview_token"]) == 1 {
		token = q.Get("preview_token")
	}
	s.finishPersonImport(w, r, st, input, 0, preview, token)
}

func (s *Handler) importPeopleAttachment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	st, ok := s.Store.(interface {
		PersonImportStore
		GetFileMetadata(ctx context.Context, id int64) (*store.FileMetadata, error)
	})
	if !ok || s.OpenFileContent == nil {
		apiwire.WriteError(w, 503, "person_imports_unavailable", "Person imports are unavailable")
		return
	}
	var req PersonImportAttachmentRequest
	if !apiwire.DecodeEntityRequest(w, r, &req, "contact attachment") {
		return
	}
	if req.AttachmentID <= 0 {
		apiwire.WriteError(w, 400, "invalid_attachment_id", "Provide a positive attachment ID")
		return
	}
	missing := func() {
		apiwire.WriteError(w, 404, "file_content_unavailable", "msgvault doesn't have this file's contents.")
	}
	tooLarge := func() {
		apiwire.WriteError(w, 413, "contact_file_too_large", "This file is larger than 10 MB. Download it, split it, and import each part in Settings › Contacts.")
	}
	file, err := st.GetFileMetadata(r.Context(), req.AttachmentID)
	switch {
	case err != nil:
		s.writePersonError(w, err)
		return
	case file == nil || file.URL != "" || file.ContentHash == "":
		missing()
		return
	case file.Size > contactfile.MaxImportBytes:
		tooLarge()
		return
	}
	content, _, err := s.OpenFileContent(r.Context(), *file)
	if errors.Is(err, os.ErrNotExist) {
		missing()
		return
	}
	if err != nil {
		apiwire.WriteError(w, 500, "internal_error", "Failed to open file content")
		return
	}
	data, err := io.ReadAll(io.LimitReader(content, contactfile.MaxImportBytes+1))
	closeErr := content.Close()
	switch {
	case err != nil || closeErr != nil:
		apiwire.WriteError(w, 500, "internal_error", "Failed to read file content")
		return
	case len(data) > contactfile.MaxImportBytes:
		tooLarge()
		return
	case vcard.ContentHash(data) != file.ContentHash:
		apiwire.WriteError(w, 500, "internal_error", "File content does not match its saved hash")
		return
	}
	input, err := contactfile.Parse(r.Context(), "vcard", bytes.NewReader(data))
	switch {
	case errors.Is(err, contactfile.ErrNoEntries), errors.Is(err, contactfile.ErrNoCards):
		apiwire.WriteError(w, 422, "contact_file_empty", "This file has no contacts.")
	case errors.Is(err, contactfile.ErrTooManyEntries), len(input.Entries) > 20:
		apiwire.WriteError(w, 413, "too_many_contacts", "This file has more than 20 contacts. Download it, then import it in Settings › Contacts.")
	case err != nil:
		s.writePersonError(w, err)
	default:
		input.MessageID = &file.MessageID
		input.FileName = filepath.Base(cmp.Or(strings.TrimSpace(file.Filename), "contact.vcf"))
		s.finishPersonImport(w, r, st, input, req.AttachmentID, !req.Apply, req.PreviewToken)
	}
}

func (s *Handler) finishPersonImport(w http.ResponseWriter, r *http.Request, st PersonImportStore, input store.PersonImportInput, attachmentID int64, preview bool, supplied string) {
	nonce, _, _ := strings.Cut(supplied, ".")
	if preview {
		nonce = rand.Text()
	}
	mac := hmac.New(sha256.New, importPreviewKey())
	mac.Write([]byte(nonce + "\x00" + input.Format + "\x00" + input.ContentSHA256 + "\x00" + strconv.FormatInt(attachmentID, 10)))
	signature := hex.EncodeToString(mac.Sum(nil))
	token := nonce + "." + signature
	if !preview && !hmac.Equal([]byte(supplied), []byte(token)) {
		apiwire.WriteError(w, http.StatusConflict, "contact_import_preview_required", "Preview this file again before saving")
		return
	}
	if !preview {
		input.Receipt = signature
	}
	report, err := st.ImportPeopleContext(r.Context(), input, preview)
	if !preview { // a failed save may still have committed earlier batches
		s.RefreshIdentityCache(r.Context())
	}
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	status := http.StatusCreated
	if preview {
		report.PreviewToken = token
		status = http.StatusOK
	}
	apiwire.WriteJSON(w, status, report)
}
