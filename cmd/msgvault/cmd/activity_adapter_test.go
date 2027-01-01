package cmd

import (
	"bytes"
	"fmt"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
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
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	part, err := writer.CreateFormFile("file", "plan.txt")
	r.NoError(err)
	_, err = part.Write([]byte("meeting"))
	r.NoError(err)
	r.NoError(writer.Close())
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, fmt.Sprintf("/api/v1/days/entries/%d/files", note.ID), &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	resp := httptest.NewRecorder()
	srv.Router().ServeHTTP(resp, req)
	r.Equal(http.StatusCreated, resp.Code, resp.Body.String())
	entries, err := st.ListDailyNoteEntriesContext(ctx, note.LocalDate, 1, 0)
	r.NoError(err)
	r.Len(entries, 1)
	r.Len(entries[0].Files, 1)
	r.Equal("plan.txt", entries[0].Files[0].Filename)
}
