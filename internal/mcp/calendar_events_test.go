package mcp

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query/querytest"
	"go.kenn.io/msgvault/internal/store"
)

type calendarEventsTestBackend struct {
	calls    int
	from, to time.Time
}

func (s *calendarEventsTestBackend) ListCalendarOccurrencesContext(_ context.Context, from, to time.Time) (store.CalendarOccurrencePage, error) {
	s.calls++
	s.from, s.to = from, to
	return store.CalendarOccurrencePage{Occurrences: []store.CalendarOccurrence{{Subject: "Planning"}}}, nil
}

func TestCalendarEventsTool(t *testing.T) {
	for _, tc := range []struct {
		permission string
		available  bool
	}{{"calendar.event.read", true}, {"message.read", false}, {"calendar.read", false}} {
		t.Run(tc.permission, func(t *testing.T) {
			assertions := assert.New(t)
			backend := &calendarEventsTestBackend{}
			opts := ServeOptions{Engine: &querytest.MockEngine{}, CalEvents: backend, DelegatedOnly: true, GrantPermissions: []string{tc.permission}}
			tools := map[string]bool{}
			for _, d := range operationCatalog(opts, nil) {
				tools[d.name] = true
			}
			assertions.Equal(tc.available, tools[ToolListCalendarEvents])
			if !tc.available {
				return
			}
			result := rawCallTool(t, opts, ToolListCalendarEvents, map[string]any{"from": "2027-03-01T00:00:00Z", "to": "2027-03-02T00:00:00Z"})
			require.NotEqual(t, true, result["isError"], fmt.Sprint(result["content"]))
			assertions.Contains(fmt.Sprint(result), "Planning")
			assertions.Equal(time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC), backend.from)
			assertions.Equal(time.Date(2027, 3, 2, 0, 0, 0, 0, time.UTC), backend.to)

			for _, invalid := range []struct {
				name string
				args map[string]any
				want string
			}{
				{"bad from", map[string]any{"from": "not-a-date", "to": "2027-03-02T00:00:00Z"}, "expected RFC3339"},
				{"bad to", map[string]any{"from": "2027-03-01T00:00:00Z", "to": "not-a-date"}, "expected RFC3339"},
				{"reversed window", map[string]any{"from": "2027-03-02T00:00:00Z", "to": "2027-03-01T00:00:00Z"}, "from must be before to"},
				{"equal window", map[string]any{"from": "2027-03-01T00:00:00Z", "to": "2027-03-01T00:00:00Z"}, "from must be before to"},
			} {
				t.Run(invalid.name, func(t *testing.T) {
					before := backend.calls
					res := rawCallTool(t, opts, ToolListCalendarEvents, invalid.args)
					assert.Equal(t, true, res["isError"])
					assert.Contains(t, fmt.Sprint(res["content"]), invalid.want)
					assert.Equal(t, before, backend.calls)
				})
			}
		})
	}
}

func (s *calendarEventsTestBackend) PrepareMeetingContext(_ context.Context, ref string, include bool) (store.MeetingPrep, error) {
	s.calls++
	if !include || ref != "evt:7" {
		return store.MeetingPrep{}, store.ErrInvalidActivityRequest
	}
	return store.MeetingPrep{Ref: ref, Decision: "prepare", CardRefs: []string{"person:8"}}, nil
}

func TestPrepareMeetingTool(t *testing.T) {
	backend := &calendarEventsTestBackend{}
	opts := ServeOptions{Engine: &querytest.MockEngine{}, CalEvents: backend, Families: &ArchiveFamilies{CalendarRecords: true}}
	assert.Contains(t, toolsByName(t, rawListTools(t, opts, false)), ToolPrepareMeeting)
	args := map[string]any{"ref": "evt:7", "include_internal": true}
	result := rawCallTool(t, opts, ToolPrepareMeeting, args)
	require.NotEqual(t, true, result["isError"], fmt.Sprint(result))
	assert.Contains(t, fmt.Sprint(result), "person:8")
	opts.Families = &ArchiveFamilies{Meetings: true}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolPrepareMeeting)
	opts.Families = &ArchiveFamilies{CalendarRecords: true}
	opts.DelegatedOnly = true
	opts.GrantPermissions = []string{"calendar.event.read"}
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, false)), ToolPrepareMeeting)
	h := &handlers{delegatedOnly: true, calEvents: backend}
	denied, err := h.prepareMeeting(t.Context(), toolRequest{arguments: args})
	require.NoError(t, err)
	assert.True(t, denied.isError)
	assert.Equal(t, 1, backend.calls)
}
