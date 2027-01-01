package api

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/store"
)

func TestEntryLinkTitlesOnlyWhenEnabled(t *testing.T) {
	t.Parallel()
	f := newActivityRouteFixture(t)
	f.server.cfg.HomeDir = t.TempDir()
	f.server.cfg.Data.DataDir = f.server.cfg.HomeDir
	gate := NewSerialOperationGate()
	f.server = NewServerWithOptions(ServerOptions{Config: f.server.cfg, Store: f.store, Logger: testLogger(), OperationGate: gate})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, os.WriteFile(f.server.cfg.ConfigFilePath(), []byte("[people.notes]\nlink_previews = true\n"), 0600))
	var visits atomic.Int32
	var writes sync.WaitGroup
	t.Cleanup(writes.Wait)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			switch visits.Add(1) {
			case 2:
				w.Header().Set("Content-Type", "text/html")
				_, _ = fmt.Fprint(w, "<title>Updated</title>")
				return
			case 3:
				http.NotFound(w, r)
				return
			}
			cancel()
			wait, stop := context.WithTimeout(r.Context(), time.Second)
			defer stop()
			release, ok := gate.BeginWorkContext(wait)
			if assert.True(t, ok, "another write can start during the fetch") {
				writes.Go(func() {
					defer release()
					assert.Eventually(t, gate.HasRequestWaiters, 2*time.Second, time.Millisecond)
				})
			}
		}
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprintf(w, "<title>Garden %s</title>", html.EscapeString(r.URL.Path))
	}))
	t.Cleanup(upstream.Close)
	seams := &remoteImageSeams{answers: map[string][]netip.Addr{"example.com": {netip.MustParseAddr("93.184.216.34")}}, upstream: upstream.Listener.Addr().String()}
	f.server.remoteImages.LookupNetIP = seams.lookup
	f.server.remoteImages.DialContext = seams.dial
	const create = "/api/v1/days/2026-10-13/entries"
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, create, strings.NewReader(fmt.Sprintf(`{"body":" http://example.com/a ","person_ids":[%d]}`, f.personID)))
	req.Header.Set("X-Api-Key", activityTestAPIKey)
	req.Header.Set("Content-Type", activityTestJSONMediaType)
	res := httptest.NewRecorder()
	f.server.Router().ServeHTTP(res, req)
	require.Equal(t, http.StatusCreated, res.Code, res.Body.String())
	list := func() map[string]string {
		res := activityRequest(t, f.server, http.MethodGet, fmt.Sprintf("/api/v1/people/%d/entries", f.personID), nil, true)
		require.Equal(t, http.StatusOK, res.Code, res.Body.String())
		var page store.PersonNoteEntriesResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &page))
		require.NotEmpty(t, page.Entries)
		return page.Entries[0].LinkTitles
	}
	assert.Equal(t, map[string]string{"http://example.com/a": "Garden /a"}, list())
	require.ErrorIs(t, ctx.Err(), context.Canceled)
	var entry store.DailyNoteEntry
	require.NoError(t, json.Unmarshal(res.Body.Bytes(), &entry))
	assert.Empty(t, entry.LinkTitles)
	edit := func(body string) {
		resp := activityRequest(t, f.server, http.MethodPatch, fmt.Sprintf("/api/v1/days/entries/%d", entry.ID), []byte(body), true)
		require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	}
	edit(`{"body":"See http://example.com/a"}`)
	assert.Equal(t, map[string]string{"http://example.com/a": "Updated"}, list())
	edit(`{"body":"Again http://example.com/a"}`)
	assert.Equal(t, map[string]string{"http://example.com/a": "Updated"}, list())
	edit(`{"kind":"call"}`)
	assert.Equal(t, 3, seams.dialCount())
	edit(`{"body":"http://example.com/b"}`)
	assert.Equal(t, map[string]string{"http://example.com/b": "Garden /b"}, list())
	toggle := func(on bool) {
		get := performSettingsRequest(t, f.server, http.MethodGet, settingsPath, nil, "", activityTestAPIKey)
		require.Equal(t, http.StatusOK, get.Code, get.Body.String())
		body := fmt.Appendf(nil, `{"updates":[{"key":"people.notes.link_previews","value":{"boolean":%t}}]}`, on)
		patch := performSettingsRequest(t, f.server, http.MethodPatch, settingsPath, body, get.Header().Get("ETag"), activityTestAPIKey)
		require.Equal(t, http.StatusOK, patch.Code, patch.Body.String())
	}
	toggle(false)
	assert.Empty(t, list())
	toggle(true)
	assert.Equal(t, map[string]string{"http://example.com/b": "Garden /b"}, list())
	toggle(false)
	edit(`{"body":"http://example.com/bc"}`)
	assert.Equal(t, 4, seams.dialCount())
	saved, err := f.store.DailyNoteLinkTitlesContext(t.Context(), []int64{entry.ID})
	require.NoError(t, err)
	assert.Empty(t, saved[entry.ID])
	edit(`{"body":"http://example.com/b"}`)
	toggle(true)
	assert.Empty(t, list())
	assert.Equal(t, 4, seams.dialCount())
	edit(`{"body":"http://example.com/6"}`)
	assert.Equal(t, map[string]string{"http://example.com/6": "Garden /6"}, list())
	toggle(false)
	const links = "http://example.com/1 http://example.com/2 http://example.com/3 http://example.com/4 http://example.com/5 http://example.com/6"
	edit(`{"body":"` + links + `"}`)
	toggle(true)
	assert.Empty(t, list())
	assert.Equal(t, 5, seams.dialCount())
	edit(`{"body":"See ` + links + `"}`)
	assert.Equal(t, 10, seams.dialCount())
	assert.Equal(t, map[string]string{
		"http://example.com/1": "Garden /1",
		"http://example.com/2": "Garden /2",
		"http://example.com/3": "Garden /3",
		"http://example.com/4": "Garden /4",
		"http://example.com/5": "Garden /5",
	}, list())
	path := fmt.Sprintf("/api/v1/people/%d/reminders", f.personID)
	preview := activityRequest(t, f.server, http.MethodPost, path+"?dry_run=true", []byte(`{"text":"Call tomorrow"}`), true)
	require.Equal(t, http.StatusOK, preview.Code, preview.Body.String())
	assert.Equal(t, 10, seams.dialCount())
	reminder := activityRequest(t, f.server, http.MethodPost, path, []byte(`{"text":"Call tomorrow","source_entry":{"date":"2026-10-14","body":" http://example.com/d "}}`), true)
	require.Equal(t, http.StatusCreated, reminder.Code, reminder.Body.String())
	assert.Equal(t, map[string]string{"http://example.com/d": "Garden /d"}, list())
	require.NoError(t, os.WriteFile(f.server.cfg.ConfigFilePath(), []byte("["), 0600))
	assert.Empty(t, list())
	require.NoError(t, os.WriteFile(f.server.cfg.ConfigFilePath(), []byte("[people.notes]\nlink_previews = true\n"), 0600))
	failed := activityRequest(t, f.server, http.MethodPost, "/api/v1/days/2026-10-15/entries", fmt.Appendf(nil, `{"body":"http://example.com/missing","person_ids":[%d]}`, f.personID), true)
	require.Equal(t, http.StatusCreated, failed.Code, failed.Body.String())
	assert.Equal(t, 12, seams.dialCount())
	assert.Empty(t, list())
}
