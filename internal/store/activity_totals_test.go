package store_test

import (
	"database/sql"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/calrecur"
	"go.kenn.io/msgvault/internal/meetinglink"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrecord"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPulseActivity(t *testing.T) {
	ctx := t.Context()
	f, person := activityfixture.New(t)
	second := storetest.NewPerson(t, f.Store)
	now := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	day := func(offset int) time.Time { return now.AddDate(0, 0, offset) }
	project := func(at time.Time, kind string, direction activityrecord.Direction, links ...activityrecord.EventPerson) int64 {
		t.Helper()
		msg := f.NewMessage().WithSentAt(at).Build()
		if activityrecord.IsMeetingMessageType(kind) {
			msg.MessageType = kind
		} else if kind != "email" {
			id, err := f.Store.EnsureConversationWithTypeContext(ctx, f.Source.ID, kind, kind, kind)
			require.NoError(t, err)
			msg.ConversationID = id
		}
		id, err := f.Store.UpsertMessage(msg)
		require.NoError(t, err)
		p := activityfixture.ForMessage(t, f, id, person, at)
		p.Event.Direction = direction
		p.Event.Persons = links
		_, err = activityrepo.New(f.Store).ProjectActivityBatchContext(ctx, []activityrepo.Projection{p})
		require.NoError(t, err)
		return id
	}
	direct := activityrecord.EventPerson{PersonID: person, Role: activityrecord.RoleAddressed, Evidence: activityrecord.EvidenceDirect}
	other := direct
	other.PersonID = second
	present := direct
	present.Evidence = activityrecord.EvidenceCoPresence
	const inbound, outbound = activityrecord.DirectionInbound, activityrecord.DirectionOutbound
	project(day(-84), "email", inbound, direct)
	project(day(-83), "email", inbound, direct, other)
	project(now, "direct_chat", inbound, direct)
	project(now, "other", inbound, direct)
	event := project(now, "calendar_event", outbound, direct)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, event, []byte(
		`{"id":"single","start":{"dateTime":"2026-09-16T12:00:00Z"},"end":{"dateTime":"2026-09-16T13:00:00Z"}}`), "gcal_json"))
	home := pulseCalendarEvent(t, f, person, now,
		`{"id":"home","eventType":"workingLocation","start":{"date":"2026-09-16"},"end":{"date":"2026-09-17"}}`)
	require.NoError(t, f.Store.SetMessageMetadataContext(ctx, home, sql.NullString{String: `{"event_type":"workingLocation"}`, Valid: true}))
	project(now.Add(time.Minute), "email", outbound, direct)
	project(now, "email", outbound, present)
	project(now, "email", outbound)
	read := func(want int) []store.PulseActivityDay {
		t.Helper()
		days, streak, err := f.Store.PulseActivityContext(ctx, now)
		require.NoError(t, err)
		assert.Equal(t, want, streak)
		return days
	}
	assert.Equal(t, []store.PulseActivityDay{
		{Date: day(-83).Format(time.DateOnly), Email: 1},
		{Date: "2026-09-16", Chat: 1, Meeting: 1, Other: 1},
	}, read(0))
	linkPulseRecording(t, f, person, event, now, now)
	// A calendar event without direct evidence cannot hide its recording.
	indirect := project(day(-2), "calendar_event", inbound, present)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, indirect, []byte(
		`{"id":"indirect","start":{"dateTime":"2026-09-14T12:00:00Z"},"end":{"dateTime":"2026-09-14T13:00:00Z"}}`), "gcal_json"))
	linkPulseRecording(t, f, person, indirect, day(-2), day(-2))

	// Each occurrence counts on its calendar day, even with a later recording.
	series := project(day(-8), "calendar_event", outbound, direct)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, series, []byte(
		`{"id":"series","start":{"dateTime":"2026-09-08T12:00:00Z"},"end":{"dateTime":"2026-09-08T13:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=2"]}`), "gcal_json"))
	linkPulseRecording(t, f, person, series, day(-8), day(-7))
	linkPulseRecording(t, f, person, series, day(-1), now)
	// Two recordings without a calendar event count once on the earlier day.
	later := project(day(-4), "meeting_transcript", inbound, direct)
	earlier := project(day(-5), "meeting_transcript", inbound, direct)
	_, err := f.Store.DecideMeetingLinkContext(ctx,
		meetinglink.Ref{Kind: meetinglink.Message, MessageID: later},
		meetinglink.Ref{Kind: meetinglink.Message, MessageID: earlier}, "link")
	require.NoError(t, err)
	assert.Equal(t, []store.PulseActivityDay{
		{Date: day(-83).Format(time.DateOnly), Email: 1},
		{Date: "2026-09-08", Meeting: 1},
		{Date: "2026-09-11", Meeting: 1},
		{Date: "2026-09-14", Meeting: 1},
		{Date: "2026-09-15", Meeting: 1},
		{Date: "2026-09-16", Chat: 1, Meeting: 1, Other: 1},
	}, read(0))
	project(day(-3), "email", outbound, direct)
	project(day(-1), "email", outbound, direct)
	read(1)
	project(now, "email", outbound, direct, other)
	project(now, "email", outbound, direct)
	read(2)
	project(day(-2), "email", outbound, direct)
	for i := 4; i <= 85; i++ {
		project(day(-i), "email", outbound, direct)
	}
	assert.Len(t, read(86), 84)

	// A policy change hides the entire thread even before projection catches up.
	_, err = activityfixture.Exec(ctx, f.Store, `INSERT INTO conversation_policy (conversation_id,effective_tier) VALUES (?,'cold')`, f.ConvID)
	require.NoError(t, err)
	assert.Equal(t, []store.PulseActivityDay{{Date: "2026-09-16", Chat: 1, Other: 1}}, read(0))
}

func pulseCalendarEvent(t *testing.T, f *storetest.Fixture, person int64, at time.Time, raw string) int64 {
	t.Helper()
	msg := f.NewMessage().WithSentAt(at).Build()
	msg.MessageType = "calendar_event"
	id, err := f.Store.UpsertMessage(msg)
	require.NoError(t, err)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(t.Context(), id, []byte(raw), "gcal_json"))
	projectPulseMeeting(t, f, person, id, at)
	return id
}

func projectPulseMeeting(t *testing.T, f *storetest.Fixture, person, id int64, at time.Time) {
	t.Helper()
	p := activityfixture.ForMessage(t, f, id, person, at)
	p.Event.Timezone = at.Location().String()
	_, offset := at.Zone()
	p.Event.UTCOffsetMinutes = offset / 60
	p.Event.LocalDate = at.Format(time.DateOnly)
	_, err := activityrepo.New(f.Store).ProjectActivityBatchContext(t.Context(), []activityrepo.Projection{p})
	require.NoError(t, err)
}

func linkPulseRecording(t *testing.T, f *storetest.Fixture, person, event int64, start, recorded time.Time) {
	t.Helper()
	msg := f.NewMessage().WithSentAt(recorded).Build()
	msg.MessageType = "meeting_transcript"
	note, err := f.Store.UpsertMessage(msg)
	require.NoError(t, err)
	projectPulseMeeting(t, f, person, note, recorded)
	_, err = f.Store.DecideMeetingLinkContext(t.Context(),
		meetinglink.Ref{Kind: meetinglink.Event, MessageID: event, Identity: calrecur.Identity{Instant: start}},
		meetinglink.Ref{Kind: meetinglink.Message, MessageID: note}, "link")
	require.NoError(t, err)
}

func TestPulseMeetingOnTwoCalendars(t *testing.T) {
	f, person := activityfixture.New(t)
	start := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	addCalendar := func(calendar string) *storetest.Fixture {
		t.Helper()
		source, err := f.Store.GetOrCreateSource("gcal", calendar)
		require.NoError(t, err)
		require.NoError(t, f.Store.UpdateSourceSyncConfig(t.Context(), source.ID, `{"calendar_id":"`+calendar+`","time_zone":"UTC"}`))
		conv, err := f.Store.EnsureConversationWithTypeContext(t.Context(), source.ID, "sync", "calendar", "Sync")
		require.NoError(t, err)
		return &storetest.Fixture{T: t, Store: f.Store, Source: source, ConvID: conv}
	}
	calendars := []*storetest.Fixture{addCalendar("work@example.test"), addCalendar("team@example.test")}
	addCopies := func(at time.Time, raw string) (ids []int64) {
		t.Helper()
		for _, calendar := range calendars {
			ids = append(ids, pulseCalendarEvent(t, calendar, person, at, raw))
		}
		return ids
	}
	copies := addCopies(start,
		`{"id":"sync","iCalUID":"sync@example.test","start":{"dateTime":"2026-09-16T12:00:00Z"},"end":{"dateTime":"2026-09-16T13:00:00Z"}}`)
	require.NotEqual(t, copies[0], copies[1])
	linkPulseRecording(t, f, person, copies[1], start, start.Add(time.Minute))

	days, _, err := f.Store.PulseActivityContext(t.Context(), start.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, []store.PulseActivityDay{{Date: "2026-09-16", Meeting: 1}}, days)

	// Two meetings in one calendar stay two, even when a move gives them one time.
	addCopies(start.AddDate(0, 0, -2),
		`{"id":"daily","iCalUID":"daily@example.test","start":{"dateTime":"2026-09-14T12:00:00Z"},"end":{"dateTime":"2026-09-14T13:00:00Z"},"recurrence":["RRULE:FREQ=DAILY;COUNT=2"]}`)
	addCopies(start.AddDate(0, 0, -1),
		`{"id":"moved","recurringEventId":"daily","iCalUID":"daily@example.test","originalStartTime":{"dateTime":"2026-09-14T12:00:00Z"},"start":{"dateTime":"2026-09-15T12:00:00Z"},"end":{"dateTime":"2026-09-15T13:00:00Z"}}`)
	days, _, err = f.Store.PulseActivityContext(t.Context(), start.Add(time.Hour))
	require.NoError(t, err)
	assert.Equal(t, []store.PulseActivityDay{{Date: "2026-09-15", Meeting: 2}, {Date: "2026-09-16", Meeting: 1}}, days)
}

func TestPulseRecordingAtGridStart(t *testing.T) {
	f, person := activityfixture.New(t)
	start := time.Date(2026, 6, 24, 23, 55, 0, 0, time.UTC)
	event := pulseCalendarEvent(t, f, person, start,
		`{"id":"late","start":{"dateTime":"2026-06-24T23:55:00Z"},"end":{"dateTime":"2026-06-25T00:30:00Z"}}`)
	linkPulseRecording(t, f, person, event, start, start.Add(10*time.Minute))

	// As the grid advances from June 24 to June 25, the meeting drops out.
	now := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	days, _, err := f.Store.PulseActivityContext(t.Context(), now.AddDate(0, 0, -1))
	require.NoError(t, err)
	require.Equal(t, []store.PulseActivityDay{{Date: "2026-06-24", Meeting: 1}}, days)
	days, _, err = f.Store.PulseActivityContext(t.Context(), now)
	require.NoError(t, err)
	assert.Empty(t, days)
}

func TestPulseRepeatingMeetings(t *testing.T) {
	f, person := activityfixture.New(t)
	now := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	pulseCalendarEvent(t, f, person, now.AddDate(0, 0, -364),
		`{"id":"old","start":{"dateTime":"2025-09-17T12:00:00Z"},"end":{"dateTime":"2025-09-17T13:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY"]}`)
	first := time.Date(2026, 7, 2, 12, 0, 0, 0, time.UTC)
	series := pulseCalendarEvent(t, f, person, first,
		`{"id":"new","start":{"dateTime":"2026-07-02T12:00:00Z"},"end":{"dateTime":"2026-07-02T13:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=11","EXDATE:20260702T120000Z"]}`)
	pulseCalendarEvent(t, f, person, now.AddDate(0, 0, -70),
		`{"id":"cancel","recurringEventId":"old","originalStartTime":{"dateTime":"2026-07-08T12:00:00Z"},"status":"cancelled"}`)
	pulseCalendarEvent(t, f, person, now.AddDate(0, 0, -68),
		`{"id":"move","recurringEventId":"new","originalStartTime":{"dateTime":"2026-07-09T12:00:00Z"},"start":{"dateTime":"2026-07-10T12:00:00Z"},"end":{"dateTime":"2026-07-10T13:00:00Z"}}`)
	// Eleven Wednesdays after the cancellation and ten meetings in the
	// new series after excluding July 2 and moving July 9 to July 10.
	var want []store.PulseActivityDay
	for _, date := range []string{
		"07-01", "07-10", "07-15", "07-16", "07-22", "07-23", "07-29", "07-30",
		"08-05", "08-06", "08-12", "08-13", "08-19", "08-20", "08-26", "08-27",
		"09-02", "09-03", "09-09", "09-10", "09-16",
	} {
		want = append(want, store.PulseActivityDay{Date: "2026-" + date, Meeting: 1})
	}
	check := func() {
		t.Helper()
		days, _, err := f.Store.PulseActivityContext(t.Context(), now)
		require.NoError(t, err)
		assert.Equal(t, want, days)
	}
	check()
	held := first.AddDate(0, 0, 14)
	linkPulseRecording(t, f, person, series, held, held.AddDate(0, 0, 1))
	check()
}

func TestPulseAllDayMeetingEastOfUTC(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Tokyo")
	require.NoError(t, err)
	now := time.Date(2026, 9, 16, 8, 0, 0, 0, loc)
	f, person := activityfixture.New(t)
	pulseCalendarEvent(t, f, person, now.Add(time.Hour),
		`{"id":"today","start":{"date":"2026-09-16"},"end":{"date":"2026-09-17"}}`)
	pulseCalendarEvent(t, f, person, now.Add(6*time.Hour),
		`{"id":"later","start":{"dateTime":"2026-09-16T14:00:00+09:00"},"end":{"dateTime":"2026-09-16T15:00:00+09:00"}}`)
	days, _, err := f.Store.PulseActivityContext(t.Context(), now)
	require.NoError(t, err)
	assert.Equal(t, []store.PulseActivityDay{{Date: "2026-09-16", Meeting: 1}}, days)
}
