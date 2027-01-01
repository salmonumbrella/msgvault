package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
)

func TestPersonReminderRoutes(t *testing.T) {
	f := newActivityRouteFixture(t)
	f.server.cfg.HomeDir = t.TempDir()
	path := fmt.Sprintf("/api/v1/people/%d/reminders", f.personID)

	for _, q := range []string{"dry_run=", "dry_run=false&dry_run=true", "dry_run=true;preview=1"} {
		resp := activityRequest(t, f.server, http.MethodPost, path+"?"+q, []byte(`{"text":"Send tomorrow"}`), true)
		assert.Equal(t, http.StatusBadRequest, resp.Code, q)
	}
	before := activityRequest(t, f.server, http.MethodGet, "/api/v1/reminders", nil, true)
	require.Equal(t, http.StatusOK, before.Code)
	assert.Contains(t, before.Body.String(), `"reminders":[]`)

	preview := activityRequest(t, f.server, http.MethodPost, path+"?dry_run=true",
		[]byte(`{"text":"Send the deck tomorrow"}`), true)
	require.Equal(t, http.StatusOK, preview.Code, preview.Body.String())
	var dry store.PersonReminder
	require.NoError(t, json.Unmarshal(preview.Body.Bytes(), &dry))
	assert.Equal(t, int64(0), dry.ID)
	assert.Equal(t, "Send the deck", dry.Title)

	missing := activityRequest(t, f.server, http.MethodPost, path, []byte(`{"text":"Send the deck"}`), true)
	assert.Equal(t, http.StatusUnprocessableEntity, missing.Code)
	assert.Contains(t, missing.Body.String(), "reminder_date_missing")

	created := activityRequest(t, f.server, http.MethodPost, path,
		[]byte(`{"title":"Call back","due_date":"2026-10-20"}`), true)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	list := activityRequest(t, f.server, http.MethodGet, "/api/v1/reminders?due_on_or_before=2026-10-31", nil, true)
	require.Equal(t, http.StatusOK, list.Code)
	assert.Contains(t, list.Body.String(), `"Call back"`)

	var made store.PersonReminder
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &made))
	item := fmt.Sprintf("/api/v1/reminders/%d", made.ID)
	call := func(method, suffix, body string) store.PersonReminder {
		t.Helper()
		resp := activityRequest(t, f.server, method, item+suffix, []byte(body), true)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
		var result store.PersonReminder
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &result))
		return result
	}
	snoozed := call(http.MethodPost, "/snooze", `{"until":"2026-10-27"}`)
	assert.Equal(t, "2026-10-27", snoozed.EffectiveDate)
	keep := call(http.MethodPatch, "", `{"title":"Call back soon","due_date":"2026-10-21"}`)
	assert.Equal(t, "Call back soon", keep.Title)
	assert.Equal(t, snoozed.SnoozedUntil, keep.SnoozedUntil)
	cleared := call(http.MethodPatch, "", `{"snoozed_until":null}`)
	assert.Nil(t, cleared.SnoozedUntil)
	assert.Equal(t, "2026-10-21", cleared.EffectiveDate)
	completed := call(http.MethodPost, "/complete", "")
	require.NotNil(t, completed.CompletedAt)
	assert.Equal(t, completed.CompletedAt, call(http.MethodPost, "/complete", "").CompletedAt)
	assert.Nil(t, call(http.MethodPost, "/reopen", "").CompletedAt)
	for _, bad := range []string{`{"title":null}`, `{"due_date":null}`, `{"snoozed_until":""}`, `{"unknown":1}`, `{}`} {
		resp := activityRequest(t, f.server, http.MethodPatch, item, []byte(bad), true)
		assert.Equal(t, http.StatusBadRequest, resp.Code, bad)
	}
	mixed := activityRequest(t, f.server, http.MethodPost, path, []byte(`{"text":"tomorrow","title":""}`), true)
	assert.Equal(t, http.StatusBadRequest, mixed.Code)
	assert.Contains(t, mixed.Body.String(), "invalid_reminder")
	for _, q := range []string{"limit=0", "limit=501", "offset=-1", "person_id=0", "person_id=", "include_completed=true&include_completed=false", "due_on_or_before=2026-02-30", "include_completed=none"} {
		resp := activityRequest(t, f.server, http.MethodGet, "/api/v1/reminders?"+q, nil, true)
		assert.Equal(t, http.StatusBadRequest, resp.Code, q)
	}
	anonymous := activityRequest(t, f.server, http.MethodGet, "/api/v1/reminders", nil, false)
	assert.Equal(t, http.StatusUnauthorized, anonymous.Code)
}

func TestCreatePersonReminderUsesActivityTimezone(t *testing.T) {
	f := newActivityRouteFixture(t)
	f.server.cfg.HomeDir = t.TempDir()
	f.server.cfg.Activity.Timezone = "Pacific/Kiritimati"
	f.server.clock = func() time.Time { return time.Date(2026, 10, 13, 23, 0, 0, 0, time.UTC) }
	resp := activityRequest(t, f.server, http.MethodPost, fmt.Sprintf("/api/v1/people/%d/reminders", f.personID), []byte(`{"text":"Send the deck tomorrow"}`), true)
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	var r store.PersonReminder
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &r))
	assert.Equal(t, "2026-10-15", r.DueDate)
}
