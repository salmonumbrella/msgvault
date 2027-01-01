package directory_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestNoteCaptureOwnerOnly(t *testing.T) {
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("imap", "alex@example.test")
	require.NoError(t, err)
	cfg := &config.Config{Server: config.ServerConfig{APIPort: 8080, APIKey: "test-owner", AgentAccess: true}}
	srv := api.NewServerWithOptions(api.ServerOptions{Config: cfg, Store: st, Logger: slog.New(slog.DiscardHandler)})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	router := srv.Router()
	body := fmt.Sprintf(`{"label":"note-test","permissions":[%q],"source_ids":[%d]}`, agentgrant.PermissionMessageRead, src.ID)
	issued := apitest.DoRequest(t, router, http.MethodPost, "/api/v1/agent-tokens", []byte(body), map[string]string{"X-Api-Key": cfg.Server.APIKey})
	require.Equal(t, 201, issued.Code, issued.Body.String())
	var grant struct {
		Secret string `json:"secret"`
	}
	require.NoError(t, json.Unmarshal(issued.Body.Bytes(), &grant))
	require.NotEmpty(t, grant.Secret)
	for method, path := range map[string]string{"capture": "/days/entries/1/capture", "list": "/people/1/note-captures", "decide": "/note-captures/1/decisions"} {
		verb := http.MethodPost
		if method == "list" {
			verb = http.MethodGet
		}
		for _, headers := range []map[string]string{nil, {apiprotocol.AgentTokenHeader: grant.Secret}} {
			resp := apitest.DoRequest(t, router, verb, "/api/v1"+path, nil, headers)
			assert.Contains(t, []int{401, 403}, resp.Code, path)
		}
	}
}

func TestNoteCaptureErrors(t *testing.T) {
	srv, _ := newOrganizationTestServerWithStore(t)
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
}

func TestNoteCaptureDecide(t *testing.T) {
	srv, st := newOrganizationTestServerWithStore(t)
	person := seedAPIPerson(t, st)
	other := apitest.MustParticipant(t, st, "other@example.test", "Other", "example.test")
	linked, _, err := st.CreatePersonFromParticipant(other)
	require.NoError(t, err)
	note, err := st.CreateDailyNoteEntryContext(t.Context(), store.DailyNoteEntryInput{LocalDate: "2026-10-13", PersonIDs: []int64{person}, Body: "Birthday May 14. Friend Rowan"})
	require.NoError(t, err)
	snap, err := st.ReadNoteSnapshot(t.Context(), person, note.ID)
	require.NoError(t, err)
	id, err := st.StartNoteCapture(t.Context(), "api", snap)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind("UPDATE person_note_captures SET status='proposed' WHERE id=?"), id)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO person_note_capture_items(capture_id,ordinal,proposal_json) VALUES(?,1,?), (?,2,?)`), id, `{"kind":"date","quote":"Birthday May 14","date_kind":"birthday","month":5,"day":14}`, id, `{"kind":"mention","quote":"Rowan","value":"Rowan"}`)
	require.NoError(t, err)
	srv.SetNoteCaptureRunner(func(ctx context.Context, _, _ int64) (*store.NoteCapture, error) {
		return st.GetNoteCaptureContext(ctx, id)
	})
	router := srv.Router()
	resp := apitest.DoRequest(t, router, http.MethodPost, fmt.Sprintf("/api/v1/days/entries/%d/capture", note.ID), []byte(fmt.Sprintf(`{"person_id":%d}`, person)), nil)
	require.Equal(t, 200, resp.Code, resp.Body.String())
	path := fmt.Sprintf("/api/v1/note-captures/%d/decisions", id)
	resp = apitest.DoRequest(t, router, http.MethodPost, path, []byte(`{"decisions":[{"item_id":2,"accept":false},{"item_id":1,"accept":true,"proposal":{"kind":"date","quote":"Birthday May 14","date_kind":"birthday","month":5,"day":32}}]}`), nil)
	assert.Equal(t, 400, resp.Code)
	for _, last := range []string{`{"item_id":2,"accept":true}`, `{"item_id":3,"accept":false}`, `{"item_id":2}`, `{"item_id":2,"accept":null}`} {
		resp = apitest.DoRequest(t, router, http.MethodPost, path, []byte(fmt.Sprintf(`{"decisions":[{"item_id":1,"accept":true},%s]}`, last)), nil)
		assert.Equal(t, 400, resp.Code)
	}
	resp = apitest.DoRequest(t, router, http.MethodGet, fmt.Sprintf("/api/v1/people/%d/note-captures?status=proposed", person), nil, nil)
	require.Equal(t, 200, resp.Code)
	assert.Equal(t, 2, strings.Count(resp.Body.String(), "pending"))
	accept := fmt.Sprintf(`{"decisions":[{"item_id":1,"accept":true},{"item_id":2,"accept":true,"person_id":%d}]}`, linked.ID)
	resp = apitest.DoRequest(t, router, http.MethodPost, path, []byte(accept), nil)
	require.Equal(t, 200, resp.Code, resp.Body.String())
	assert.Contains(t, resp.Body.String(), "reviewed")
	repeat := apitest.DoRequest(t, router, http.MethodPost, path, []byte(accept), nil)
	assert.JSONEq(t, resp.Body.String(), repeat.Body.String())
}
