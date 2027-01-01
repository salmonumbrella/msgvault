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
	"go.kenn.io/msgvault/internal/api/apiwire"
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
	var problem apiwire.ErrorResponse
	require.NoError(t, json.Unmarshal(missing.Body.Bytes(), &problem))
	assert.Equal(t, "reminder_date_missing", problem.Error)
	assert.Equal(t, `No clear date. Write one such as "next Tuesday" or "Dec 5".`, problem.Message)

	created := activityRequest(t, f.server, http.MethodPost, path,
		[]byte(`{"title":"Call back","due_date":"2026-10-20"}`), true)
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())

	list := activityRequest(t, f.server, http.MethodGet, "/api/v1/reminders?due_on_or_before=2026-10-19", nil, true)
	require.Equal(t, http.StatusOK, list.Code)
	assert.NotContains(t, list.Body.String(), `"Call back"`)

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
	assert.Nil(t, call(http.MethodPost, "/reopen", "").CompletedAt)
	for _, bad := range []string{`{"title":null,"snoozed_until":null}`, `{"due_date":null,"snoozed_until":null}`, `{"snoozed_until":""}`, `{}`} {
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

	f.server.cfg.Activity.Timezone = "Pacific/Kiritimati"
	f.server.clock = func() time.Time { return time.Date(2026, 10, 13, 23, 0, 0, 0, time.UTC) }
	resp := activityRequest(t, f.server, http.MethodPost, path, []byte(`{"text":"Send the deck tomorrow"}`), true)
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	var r store.PersonReminder
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &r))
	assert.Equal(t, "2026-10-15", r.DueDate)
}

func TestPersonReminderToday(t *testing.T) {
	f := newActivityRouteFixture(t)
	f.server.cfg.HomeDir = t.TempDir()
	f.server.cfg.Activity.Timezone = "UTC"
	f.server.clock = func() time.Time { return time.Date(2026, 10, 13, 1, 0, 0, 0, time.UTC) }
	path := fmt.Sprintf("/api/v1/people/%d/reminders", f.personID)
	const local = `{"text":"Call Tuesday","today":"2026-10-12"}`
	for _, tc := range []struct {
		query, body, due string
		status           int
	}{
		{"?dry_run=true", `{"text":"Call Tuesday"}`, "2026-10-20", http.StatusOK},
		{"?dry_run=true", local, "2026-10-13", http.StatusOK},
		{"", local, "2026-10-13", http.StatusCreated},
	} {
		resp := activityRequest(t, f.server, http.MethodPost, path+tc.query, []byte(tc.body), true)
		require.Equal(t, tc.status, resp.Code, resp.Body.String())
		var reminder store.PersonReminder
		require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &reminder))
		assert.Equal(t, tc.due, reminder.DueDate)
	}
	for _, body := range []string{
		`{"text":"Call Tuesday","today":"2026-02-30"}`,
		`{"text":"Call Tuesday","today":null}`,
		`{"title":"Call","due_date":"2026-10-13","today":"2026-10-12"}`,
	} {
		resp := activityRequest(t, f.server, http.MethodPost, path, []byte(body), true)
		assert.Equal(t, http.StatusBadRequest, resp.Code, body)
		assert.Contains(t, resp.Body.String(), "invalid_reminder")
	}
}

func TestPersonReminderSourceEntry(t *testing.T) {
	f := newActivityRouteFixture(t)
	f.server.cfg.HomeDir = t.TempDir()
	path := fmt.Sprintf("/api/v1/people/%d/reminders", f.personID)
	const note = `"source_entry":{"date":"2026-10-13","kind":"call","body":"Discussed plans"}`
	const request = `{"text":"Send tomorrow","today":"2026-10-13",` + note + `}`
	for _, tc := range []struct {
		query, body string
		status      int
		code        string
	}{
		{"", `{"text":"Send tomorrow","source_entry":null}`, 400, "invalid_reminder"},
		{"", `{"text":"Send tomorrow","source_entry_id":1,` + note + `}`, 400, "invalid_reminder"},
		{"?dry_run=true", request, 400, "invalid_reminder"},
		{"", `{"text":"Send",` + note + `}`, 422, "reminder_date_missing"},
		{"", `{"text":"Send tomorrow","source_entry":{"date":"2026-10-13","body":"@[Ghost](person:999999)"}}`, 404, "not_found"},
	} {
		resp := activityRequest(t, f.server, http.MethodPost, path+tc.query, []byte(tc.body), true)
		assert.Equal(t, tc.status, resp.Code, resp.Body.String())
		assert.Contains(t, resp.Body.String(), tc.code)
	}
	notes, err := f.store.ListDailyNoteEntriesContext(t.Context(), "2026-10-13", 10, 0)
	require.NoError(t, err)
	assert.Empty(t, notes)
	resp := activityRequest(t, f.server, http.MethodPost, path, []byte(request), true)
	require.Equal(t, http.StatusCreated, resp.Code, resp.Body.String())
	var r store.PersonReminder
	require.NoError(t, json.Unmarshal(resp.Body.Bytes(), &r))
	assert.Equal(t, "2026-10-14", r.DueDate)
	notes, err = f.store.ListDailyNoteEntriesContext(t.Context(), "2026-10-13", 10, 0)
	require.NoError(t, err)
	require.Len(t, notes, 1)
	assert.Equal(t, &notes[0].ID, r.SourceEntryID)
	assert.Equal(t, "call", notes[0].Kind)
	assert.Equal(t, "Discussed plans", notes[0].Body)
}
