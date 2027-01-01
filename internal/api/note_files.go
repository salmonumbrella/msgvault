package api

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
)

const MaxNoteFileBytes = 50 << 20

var noteFileTypes = map[string]string{
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".gif": "image/gif", ".webp": "image/webp", ".txt": "text/plain", ".md": "text/markdown", ".csv": "text/csv",
}

type noteFileStore interface {
	UploadDailyNoteEntryFile(ctx context.Context, entryID int64, name, mimeType string, body io.Reader) (*store.DailyNoteEntryFile, error)
	GetDailyNoteEntryFileContext(ctx context.Context, id int64) (*store.DailyNoteEntryFile, string, error)
	DeleteDailyNoteEntryFileContext(ctx context.Context, id int64) error
}

func registerNoteFileRoutes(api huma.API) {
	add := apiwire.NewOperation("addDayEntryFile", http.MethodPost, "/days/entries/{id}/files", "Attach a file to a daily entry")
	add.Parameters = []*huma.Param{apiwire.PathIntegerParam("Daily entry ID")}
	add.RequestBody = &huma.RequestBody{Required: true, Content: map[string]*huma.MediaType{
		"multipart/form-data": {Schema: &huma.Schema{Type: huma.TypeObject, Required: []string{"file"}, Properties: map[string]*huma.Schema{
			"file": {Type: huma.TypeString, Format: "binary", Description: "PDF, PNG, JPEG, GIF, WebP, text, Markdown or CSV, up to 50 MiB"},
		}}},
	}}
	add.Responses = apiwire.JSONResponsesFor[store.DailyNoteEntryFile](api, http.StatusCreated)
	apiwire.AddErrorResponses(api, add.Responses, 400, 401, 403, 404, 413, 415, 500, 503)
	apiwire.RegisterRawRoute(api, add, withServer((*Server).handleNoteFile))

	get := apiwire.NewOperation("getDayEntryFileContent", http.MethodGet, "/days/entries/files/{id}/content", "Download a daily entry file")
	get.Parameters = []*huma.Param{apiwire.PathIntegerParam("Daily entry file ID")}
	get.Responses = apiwire.BinaryResponsesFor(api, "*/*", 400, 401, 403, 404, 500, 503)
	apiwire.RegisterRawRoute(api, get, withServer((*Server).handleNoteFile))

	del := apiwire.NewOperation("deleteDayEntryFile", http.MethodDelete, "/days/entries/files/{id}", "Remove a file from a daily entry")
	del.Parameters = get.Parameters
	del.Responses = apiwire.RawHumaResponses(http.StatusNoContent)
	apiwire.AddErrorResponses(api, del.Responses, 400, 401, 403, 404, 500, 503)
	apiwire.RegisterRawRoute(api, del, withServer((*Server).handleNoteFile))
}

func isNoteFileUpload(r *http.Request) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/days/entries/")
	id, tail, _ := strings.Cut(rest, "/")
	return ok && r.Method == http.MethodPost && id != "" && tail == "files"
}

func (s *Server) handleNoteFile(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_id", "ID must be a positive integer")
		return
	}
	st, ok := s.store.(noteFileStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "service_unavailable", "Note files are unavailable")
		return
	}
	switch r.Method {
	case http.MethodPost:
		s.uploadNoteFile(w, r, st, id)
	case http.MethodDelete:
		if err := st.DeleteDailyNoteEntryFileContext(r.Context(), id); err != nil {
			writeNoteFileError(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f, hash, err := st.GetDailyNoteEntryFileContext(r.Context(), id)
		if err != nil {
			writeNoteFileError(w, err)
			return
		}
		s.serveFileContent(w, r, store.FileMetadata{ID: id, ContentHash: hash, Filename: f.Filename, MimeType: f.MIMEType})
	}
}

func (s *Server) uploadNoteFile(w http.ResponseWriter, r *http.Request, st noteFileStore, id int64) {
	r.Body = http.MaxBytesReader(w, r.Body, MaxNoteFileBytes+(1<<20))
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeNoteFileError(w, export.ErrAttachmentTooLarge)
		} else {
			apiwire.WriteError(w, http.StatusBadRequest, "invalid_upload", "The upload could not be read.")
		}
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	file, header, err := r.FormFile("file")
	if err != nil {
		apiwire.WriteError(w, http.StatusBadRequest, "missing_file", "Send the file in a form field named \"file\".")
		return
	}
	defer func() { _ = file.Close() }()
	if header.Size > MaxNoteFileBytes {
		writeNoteFileError(w, export.ErrAttachmentTooLarge)
		return
	}
	mimeType := noteFileTypes[strings.ToLower(filepath.Ext(header.Filename))]
	if mimeType == "" {
		apiwire.WriteError(w, http.StatusUnsupportedMediaType, "unsupported_file_type", "Only PDF, PNG, JPEG, GIF, WebP, text, Markdown and CSV files can be attached.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), operationGateWaitLimit)
	defer cancel()
	done, ok := s.beginLabeledOperationGateWork(ctx, operationGateLabelFromPath(r.URL.Path))
	if !ok {
		writeOperationGateBusy(w, r, s.operationGate)
		return
	}
	defer done()
	f, err := st.UploadDailyNoteEntryFile(r.Context(), id, header.Filename, mimeType, file)
	if err != nil {
		writeNoteFileError(w, err)
		return
	}
	apiwire.WriteJSON(w, http.StatusCreated, f)
}

func writeNoteFileError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		apiwire.WriteError(w, http.StatusNotFound, "file_not_found", "This file is no longer attached to the note.")
	case errors.Is(err, store.ErrDailyNoteEntryNotFound):
		apiwire.WriteError(w, http.StatusNotFound, "entry_not_found", "This note no longer exists.")
	case errors.Is(err, export.ErrAttachmentTooLarge):
		apiwire.WriteError(w, http.StatusRequestEntityTooLarge, "file_too_large", "Files must be 50 MB or smaller.")
	default:
		apiwire.WriteError(w, http.StatusInternalServerError, "internal_error", "The server could not complete the request.")
	}
}
