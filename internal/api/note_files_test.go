package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type noteUploadStore struct {
	*store.Store

	dir string
}

func (s noteUploadStore) UploadDailyNoteEntryFile(ctx context.Context, id int64, name, mimeType string, body io.Reader) (*store.DailyNoteEntryFile, error) {
	path, h, size, err := export.StoreAttachmentStream(ctx, s.dir, body, MaxNoteFileBytes)
	if err != nil {
		return nil, err
	}
	return s.AddDailyNoteEntryFileContext(ctx, id, h, path, name, mimeType, size)
}

func noteUploadRequest(t *testing.T, id int64, name string, body io.Reader) *http.Request {
	t.Helper()
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	_, err := writer.CreateFormFile("file", name)
	require.NoError(t, err)
	head := buf.Len()
	require.NoError(t, writer.Close())
	data := io.MultiReader(bytes.NewReader(buf.Bytes()[:head]), body, bytes.NewReader(buf.Bytes()[head:]))
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("/api/v1/days/entries/%d/files", id), data)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("X-Api-Key", activityTestAPIKey)
	return req
}

func TestNoteFileUploadAndServe(t *testing.T) {
	cfg := &config.Config{Server: config.ServerConfig{APIKey: activityTestAPIKey}, Data: config.DataConfig{DataDir: t.TempDir()}}
	st := noteUploadStore{testutil.NewTestStore(t), cfg.AttachmentsDir()}
	srv := NewServer(cfg, st, nil, testLogger())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	entry, err := st.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{LocalDate: "2026-10-13", Body: "Meeting"})
	require.NoError(t, err)
	upload := func(id int64, name string, body io.Reader, status int) *httptest.ResponseRecorder {
		t.Helper()
		resp := httptest.NewRecorder()
		srv.Router().ServeHTTP(resp, noteUploadRequest(t, id, name, body))
		require.Equal(t, status, resp.Code, resp.Body.String())
		return resp
	}
	const data = "synthetic image bytes"
	resp := upload(entry.ID, "plan.PNG", strings.NewReader(data), 201)
	var file store.DailyNoteEntryFile
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &file))
	assert.Equal(t, "image/png", file.MIMEType)
	assert.Equal(t, entry.ID, file.EntryID)
	assert.NotContains(t, resp.Body.String(), "content_hash")
	list := activityRequest(t, srv, http.MethodGet, "/api/v1/days/2026-10-13/entries", nil, true)
	require.Equal(t, 200, list.Code, list.Body.String())
	var page directory.DailyNoteEntriesResponse
	require.NoError(t, json.Unmarshal(list.Body.Bytes(), &page))
	require.Len(t, page.Entries, 1)
	assert.Equal(t, []store.DailyNoteEntryFile{file}, page.Entries[0].Files)
	path := fmt.Sprintf("/api/v1/days/entries/files/%d", file.ID)
	content := activityRequest(t, srv, http.MethodGet, path+"/content", nil, true)
	require.Equal(t, 200, content.Code, content.Body.String())
	assert.Equal(t, data, content.Body.String())
	assert.Equal(t, "nosniff", content.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, contentDisposition("plan.PNG"), content.Header().Get("Content-Disposition"))
	assert.Equal(t, 204, activityRequest(t, srv, http.MethodDelete, path, nil, true).Code)
	assert.Equal(t, 404, activityRequest(t, srv, http.MethodGet, path+"/content", nil, true).Code)
	upload(entry.ID, "page.html", strings.NewReader(data), 415)
	upload(entry.ID+1, "plan.pdf", strings.NewReader(data), 404)
	upload(entry.ID, "plan.pdf", bytes.NewReader(make([]byte, MaxNoteFileBytes+1)), 413)
}

func TestNoteFileUploadBeforeGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := NewSerialOperationGate()
		release, ok := gate.BeginWork()
		require.True(t, ok)
		defer release()
		srv := NewServerWithOptions(ServerOptions{Store: noteUploadStore{}, Config: &config.Config{Server: config.ServerConfig{APIKey: activityTestAPIKey}}, Logger: testLogger(), OperationGate: gate})
		defer func() { require.NoError(t, srv.Shutdown(t.Context())) }()
		reader, writer := io.Pipe()
		defer func() { _ = reader.Close(); _ = writer.Close() }()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		req := noteUploadRequest(t, 1, "plan.pdf", reader).WithContext(ctx)
		resp := &deadlineClearingRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		go srv.Router().ServeHTTP(resp, req)
		synctest.Wait()
		assert.False(t, gate.HasRequestWaiters())
		require.Len(t, resp.readDeadlines, 1)
		assertDeadlineWithin(t, resp.readDeadlines[0], start, time.Now())
		require.NoError(t, writer.Close())
		synctest.Wait()
		assert.True(t, gate.HasRequestWaiters())
		cancel()
		synctest.Wait()
	})
}
