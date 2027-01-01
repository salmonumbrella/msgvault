package store_test

import (
	"testing"
	"time"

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
	project(now.Add(time.Minute), "calendar_event", outbound, direct)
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
	link := func(id int64, at time.Time, recorded time.Time) {
		t.Helper()
		note := project(recorded, "meeting_transcript", inbound, direct)
		_, err := f.Store.DecideMeetingLinkContext(ctx,
			meetinglink.Ref{Kind: meetinglink.Event, OccurrenceRef: meetinglink.OccurrenceRef{MessageID: id, Identity: calrecur.Identity{Instant: at}}},
			meetinglink.Ref{Kind: meetinglink.Message, OccurrenceRef: meetinglink.OccurrenceRef{MessageID: note}}, "link")
		require.NoError(t, err)
	}
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, event, []byte(
		`{"id":"single","start":{"dateTime":"2026-09-16T12:00:00Z"},"end":{"dateTime":"2026-09-16T13:00:00Z"}}`), "gcal_json"))
	link(event, now, now)
	// A calendar event without direct evidence cannot hide its recording.
	indirect := project(day(-2), "calendar_event", inbound, present)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, indirect, []byte(
		`{"id":"indirect","start":{"dateTime":"2026-09-14T12:00:00Z"},"end":{"dateTime":"2026-09-14T13:00:00Z"}}`), "gcal_json"))
	link(indirect, day(-2), day(-2))

	// A series projects only its start. A later recording still counts on its own.
	series := project(day(-8), "calendar_event", outbound, direct)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, series, []byte(
		`{"id":"series","start":{"dateTime":"2026-09-08T12:00:00Z"},"end":{"dateTime":"2026-09-08T13:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=2"]}`), "gcal_json"))
	link(series, day(-8), day(-7))
	link(series, day(-1), day(-1))
	assert.Equal(t, []store.PulseActivityDay{
		{Date: day(-83).Format(time.DateOnly), Email: 1},
		{Date: "2026-09-08", Meeting: 1},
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
	_, err := activityfixture.Exec(ctx, f.Store, `INSERT INTO conversation_policy (conversation_id,effective_tier) VALUES (?,'cold')`, f.ConvID)
	require.NoError(t, err)
	assert.Equal(t, []store.PulseActivityDay{{Date: "2026-09-16", Chat: 1, Other: 1}}, read(0))
}
