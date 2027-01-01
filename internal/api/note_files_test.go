package api

import (
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
)

type noteUploadStore struct {
	MessageStore
	noteFileStore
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
		form := multipart.NewWriter(writer)
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/api/v1/days/entries/1/files", reader)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("X-Api-Key", activityTestAPIKey)
		resp := &deadlineClearingRecorder{ResponseRecorder: httptest.NewRecorder()}
		start := time.Now()
		go srv.Router().ServeHTTP(resp, req)
		_, err := form.CreateFormFile("file", "plan.pdf")
		require.NoError(t, err)
		synctest.Wait()
		assert.False(t, gate.HasRequestWaiters())
		require.Len(t, resp.readDeadlines, 1)
		assertDeadlineWithin(t, resp.readDeadlines[0], start, time.Now())
		require.NoError(t, form.Close())
		require.NoError(t, writer.Close())
		synctest.Wait()
		assert.True(t, gate.HasRequestWaiters())
		cancel()
		synctest.Wait()
	})
}
