package cmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

// The daemon passes storeAPIAdapter, not *store.Store, to the API server.
// Keep this compile-time guard next to the production adapter so the optional
// activity interface cannot silently regress to the route's 503 fallback.
var _ directory.ReminderStore = (*storeAPIAdapter)(nil)
var _ directory.ActivityStore = (*storeAPIAdapter)(nil)

func TestStoreAPIAdapterServesActivityRoute(t *testing.T) {
	require := require.New(t)
	st := testutil.NewTestStore(t)
	participantID, err := st.EnsureParticipantByIdentifier(
		"email", "activity-adapter@example.test", "Activity Adapter")
	require.NoError(err)
	person, _, err := st.CreatePersonFromParticipant(participantID)
	require.NoError(err)

	srv := api.NewServerWithOptions(api.ServerOptions{
		Config: &config.Config{},
		Store:  &storeAPIAdapter{store: st},
		Logger: slog.New(slog.DiscardHandler),
	})
	request := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		fmt.Sprintf("/api/v1/people/%d/contact-state", person.ID),
		nil,
	)
	response := httptest.NewRecorder()
	srv.Router().ServeHTTP(response, request)

	require.Equal(http.StatusOK, response.Code, response.Body.String())
}

func TestStoreAPIAdapterNoteFileUpload(t *testing.T) {
	r := require.New(t)
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	srv := api.NewServer(cfg, &storeAPIAdapter{store: st, config: cfg}, nil, slog.New(slog.DiscardHandler))
	defer func() { r.NoError(srv.Shutdown(ctx)) }()
	note, err := st.CreateDailyNoteEntryContext(ctx, store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Meeting"})
	r.NoError(err)
	request := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, httptest.NewRequestWithContext(ctx, method, path, nil))
		return resp
	}
	upload := func(id int64, name string, body io.Reader, status int) *httptest.ResponseRecorder {
		t.Helper()
		var buf bytes.Buffer
		writer := multipart.NewWriter(&buf)
		_, err := writer.CreateFormFile("file", name)
		r.NoError(err)
		head := buf.Len()
		r.NoError(writer.Close())
		data := io.MultiReader(bytes.NewReader(buf.Bytes()[:head]), body, bytes.NewReader(buf.Bytes()[head:]))
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("/api/v1/days/entries/%d/files", id), data)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, req)
		r.Equal(status, resp.Code, resp.Body.String())
		return resp
	}
	const data = "synthetic image bytes"
	attach := func(name string) store.DailyNoteEntryFile {
		t.Helper()
		resp := upload(note.ID, name, strings.NewReader(data), http.StatusCreated)
		r.NotContains(resp.Body.String(), "content_hash")
		var file store.DailyNoteEntryFile
		r.NoError(json.Unmarshal(resp.Body.Bytes(), &file))
		return file
	}
	first := attach("plan.PNG")
	r.Equal("plan.PNG", first.Filename)
	r.Equal("image/png", first.MIMEType)
	r.Equal(note.ID, first.EntryID)
	r.Equal(first, attach("plan.PNG"))
	second := attach("plan.txt")
	r.Equal("plan.txt", second.Filename)
	r.NotEqual(first.ID, second.ID)
	list := request(http.MethodGet, "/api/v1/days/2026-10-13/entries")
	r.Equal(http.StatusOK, list.Code, list.Body.String())
	var page directory.DailyNoteEntriesResponse
	r.NoError(json.Unmarshal(list.Body.Bytes(), &page))
	r.Len(page.Entries, 1)
	r.Equal([]store.DailyNoteEntryFile{first, second}, page.Entries[0].Files)

	path := fmt.Sprintf("/api/v1/days/entries/files/%d", first.ID)
	content := request(http.MethodGet, path+"/content")
	r.Equal(http.StatusOK, content.Code, content.Body.String())
	r.Equal(data, content.Body.String())
	r.Equal("nosniff", content.Header().Get("X-Content-Type-Options"))
	r.Equal(`attachment; filename="plan.PNG"`, content.Header().Get("Content-Disposition"))
	r.Equal(http.StatusNoContent, request(http.MethodDelete, path).Code)
	r.Equal(http.StatusNotFound, request(http.MethodGet, path+"/content").Code)
	upload(note.ID, "page.html", strings.NewReader(data), http.StatusUnsupportedMediaType)
	upload(note.ID+1, "plan.pdf", strings.NewReader(data), http.StatusNotFound)
	upload(note.ID, "plan.pdf", bytes.NewReader(make([]byte, api.MaxNoteFileBytes+1)), http.StatusRequestEntityTooLarge)
}
