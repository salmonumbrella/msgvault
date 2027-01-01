package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	project := func(at time.Time, kind string, direction activityrecord.Direction, links ...activityrecord.EventPerson) {
		t.Helper()
		msg := f.NewMessage().WithSentAt(at).Build()
		if kind == "meeting" {
			msg.MessageType = "calendar_event"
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
	project(now, "meeting", outbound, direct)
	project(now.Add(time.Minute), "meeting", outbound, direct)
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
