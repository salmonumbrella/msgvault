package daemonclient_test

import (
	"encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/store"
)

func TestCalendarEventsClient(t *testing.T) {
	assertions := assert.New(t)
	requirements := require.New(t)

	from, err := time.Parse(time.RFC3339, "2027-03-01T17:00:00Z")
	requirements.NoError(err)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertions.Equal("/api/v1/calendar/events", r.URL.Path)
		assertions.Equal("2027-03-01T17:00:00Z", r.URL.Query().Get("from"))
		assertions.Equal("synthetic-owner-key", r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		assertions.NoError(json.MarshalWrite(w, store.CalendarOccurrencePage{Occurrences: []store.CalendarOccurrence{{Ref: "evt:40@20270301T170000Z", MessageID: 42, SeriesMessageID: 40, Subject: "Edited event", Status: "cancelled", Attendees: []calevent.Attendee{{Email: "guest@example.com", DisplayName: "Guest", Role: "optional", RSVP: "declined", IsCopySelf: true}}, Start: from, End: from.Add(time.Hour)}}, Unexpandable: []store.CalendarUnexpandable{{MessageID: 50, Reason: "unsupported recurrence"}}}))
	}))
	t.Cleanup(server.Close)
	client, err := daemonclient.New(daemonclient.Config{URL: server.URL, APIKey: "synthetic-owner-key", AllowInsecure: true, HTTPClient: server.Client()})
	requirements.NoError(err)
	t.Cleanup(func() { assertions.NoError(client.Close()) })
	page, err := client.ListCalendarOccurrencesContext(t.Context(), from, from.AddDate(0, 1, 0))
	requirements.NoError(err)
	requirements.Len(page.Occurrences, 1)
	assertions.Equal("evt:40@20270301T170000Z", page.Occurrences[0].Ref)
	assertions.Equal(int64(42), page.Occurrences[0].MessageID)
	assertions.Equal(int64(40), page.Occurrences[0].SeriesMessageID)
	assertions.Equal("Edited event", page.Occurrences[0].Subject)
	assertions.Equal("cancelled", page.Occurrences[0].Status)
	assertions.Equal([]calevent.Attendee{{Email: "guest@example.com", DisplayName: "Guest", Role: "optional", RSVP: "declined", IsCopySelf: true}}, page.Occurrences[0].Attendees)
	assertions.Equal([]store.CalendarUnexpandable{{MessageID: 50, Reason: "unsupported recurrence"}}, page.Unexpandable)
}

func TestPrepareMeetingClient(t *testing.T) {
	const ref = "evt:40@20270301T170000Z"
	const missing = "evt:41"
	want := store.MeetingPrep{
		Ref: ref, Subject: "Planning", Decision: "prepare",
		Warnings:      []string{"unknown_owner_response"},
		Excluded:      store.MeetingPrepExclusions{Owners: 1, Rooms: 2, MissingAddresses: 3, DeclinedGuests: 4, Duplicates: 5},
		InternalCount: 1,
		Internal:      []store.MeetingGuest{{Email: "team@example.org", Match: "saved", RSVP: "accepted", Selection: 1}},
		External:      []store.MeetingGuest{{Email: "guest@example.com", DisplayName: "Guest", Role: "organizer", Match: "saved", RSVP: "tentative", Selection: 2}},
		CardRefs:      []string{"person:9", "person:3"},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "synthetic-owner-key", r.Header.Get("X-Api-Key"))
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/calendar/events/"+ref+"/prep" {
			assert.Equal(t, "true", r.URL.Query().Get("include_internal"))
			assert.NoError(t, json.MarshalWrite(w, want))
			return
		}
		assert.Equal(t, "/api/v1/calendar/events/"+missing+"/prep", r.URL.Path)
		assert.Equal(t, "false", r.URL.Query().Get("include_internal"))
		w.WriteHeader(http.StatusNotFound)
		assert.NoError(t, json.MarshalWrite(w, map[string]string{"error": "not_found", "message": "Calendar occurrence not found"}))
	}))
	t.Cleanup(server.Close)
	client, err := daemonclient.New(daemonclient.Config{URL: server.URL, APIKey: "synthetic-owner-key", AllowInsecure: true, HTTPClient: server.Client()})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })

	got, err := client.PrepareMeetingContext(t.Context(), ref, true)
	require.NoError(t, err)
	assert.Equal(t, want, got)

	_, err = client.PrepareMeetingContext(t.Context(), missing, false)
	var apiErr *daemonclient.APIError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, http.StatusNotFound, apiErr.Status)
	assert.Equal(t, "not_found", apiErr.Code)
}
