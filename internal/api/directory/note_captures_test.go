package directory_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type noteCaptureStore struct {
	*store.Store

	person, capture int64
	status          string
	decisions       []store.NoteCaptureDecision
}

func (s *noteCaptureStore) ListPersonNoteCapturesContext(_ context.Context, person int64, status string, _ int) ([]store.NoteCapture, error) {
	s.person, s.status = person, status
	return nil, nil
}

func (s *noteCaptureStore) DecideNoteCaptureContext(_ context.Context, id int64, decisions []store.NoteCaptureDecision) (*store.NoteCapture, error) {
	s.capture, s.decisions = id, decisions
	return &store.NoteCapture{ID: id, Status: "reviewed"}, nil
}

func TestNoteCaptureDecide(t *testing.T) {
	st := &noteCaptureStore{Store: testutil.NewTestStore(t)}
	srv := newDirectoryHTTPServer(t, st)
	router := srv.Router()
	for _, test := range []struct {
		err    error
		status int
		code   string
	}{
		{peoplesweep.ErrNoteCaptureNotConfigured, 409, "not_configured"},
		{peoplesweep.ErrPersonSweepConsentRevoked, 409, "not_configured"},
		{peoplesweep.ErrNoteCaptureSourceNotAllowed, 409, "source_not_allowed"},
		{peoplesweep.ErrNoteCapturePolicyRefused, 409, "policy_refused"},
		{peoplesweep.ErrNoteCaptureEntryMismatch, 422, "entry_mismatch"},
		{peoplesweep.ErrBudgetExceeded, 429, "budget_exhausted"},
		{peoplesweep.ErrNoteCaptureProviderFailed, 502, "provider_failed"},
		{store.ErrDailyNoteEntryNotFound, 404, "not_found"},
	} {
		srv.SetNoteCaptureRunner(func(_ context.Context, person, entry int64) (*store.NoteCapture, error) {
			assert.Equal(t, int64(7), person)
			assert.Equal(t, int64(42), entry)
			return nil, test.err
		})
		resp := apitest.DoRequest(t, router, http.MethodPost, "/api/v1/days/entries/42/capture", []byte(`{"person_id":7}`), nil)
		assert.Equal(t, test.status, resp.Code, resp.Body.String())
		assert.Contains(t, resp.Body.String(), "note_capture_"+test.code)
		if test.code == "source_not_allowed" {
			assert.Contains(t, resp.Body.String(), "consent <name> --yes")
		}
	}
	capture := store.NoteCapture{ID: 9, PersonID: 7, EntryID: 42, Status: "proposed", Items: []store.NoteCaptureItem{
		{ID: 1, Decision: "pending", Proposal: peoplesweep.NoteCaptureProposal{Kind: peoplesweep.NoteCaptureDate, Quote: "Birthday May 14", QuoteEnd: len("Birthday May 14"), DateKind: "birthday", Month: 5, Day: 14}},
	}}
	srv.SetNoteCaptureRunner(func(context.Context, int64, int64) (*store.NoteCapture, error) {
		return &capture, nil
	})
	resp := apitest.DoRequest(t, router, http.MethodPost, "/api/v1/days/entries/42/capture", []byte(`{"person_id":7}`), nil)
	require.Equal(t, 200, resp.Code, resp.Body.String())
	var got store.NoteCapture
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &got))
	assert.Equal(t, capture, got)

	resp = apitest.DoRequest(t, router, http.MethodGet, "/api/v1/people/7/note-captures?status=proposed", nil, nil)
	require.Equal(t, 200, resp.Code)
	assert.Equal(t, int64(7), st.person)
	assert.Equal(t, "proposed", st.status)

	const path = "/api/v1/note-captures/9/decisions"
	for _, item := range []string{`{"item_id":1}`, `{"item_id":1,"accept":null}`} {
		resp = apitest.DoRequest(t, router, http.MethodPost, path, []byte(`{"decisions":[`+item+`]}`), nil)
		assert.Equal(t, 400, resp.Code)
	}
	assert.Nil(t, st.decisions)
	resp = apitest.DoRequest(t, router, http.MethodPost, path, []byte(`{"decisions":[{"item_id":1,"accept":true}]}`), nil)
	require.Equal(t, 200, resp.Code, resp.Body.String())
	assert.Equal(t, int64(9), st.capture)
	assert.Equal(t, []store.NoteCaptureDecision{{ItemID: 1, Accept: true}}, st.decisions)
	assert.Contains(t, resp.Body.String(), "reviewed")
}
