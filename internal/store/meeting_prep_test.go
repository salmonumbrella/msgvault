package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/sourcescope"
)

func prepPerson(t *testing.T, st *Store, email string) *Person {
	t.Helper()
	id, err := st.EnsureParticipantContext(t.Context(), email, "Guest", mime.ExtractDomain(email))
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipantContext(t.Context(), id)
	require.NoError(t, err)
	return person
}

func TestPrepareMeetingGraphPriority(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	data, id := calendarFixture(t, st, "graph", calendarRaw)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	var attendees, refs []string
	for i := range 8 {
		email := fmt.Sprintf("guest%d@team.example", i)
		refs = append(refs, fmt.Sprintf("person:%d", prepPerson(t, st, email).ID))
		attendees = append(attendees, fmt.Sprintf(`{"emailAddress":{"address":%q},"status":{"response":"tentativelyAccepted"}}`, email))
	}
	lee := prepPerson(t, st, "lee@outside.example")
	attendees = append(attendees, `{"emailAddress":{"address":"away@outside.example"},"status":{"response":"declined"}}`)
	raw := fmt.Sprintf(`{"id":"graph","start":{"dateTime":"2027-03-02T17:00:00","timeZone":"UTC"},"end":{"dateTime":"2027-03-02T18:00:00","timeZone":"UTC"},"isAllDay":false,"responseStatus":{"response":"accepted"},"attendees":[%s],"organizer":{"emailAddress":{"name":"Lee","address":"lee@outside.example"}}}`, strings.Join(attendees, ","))
	read := func(snapshot string, include bool) MeetingPrep {
		t.Helper()
		require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(snapshot), calevent.MSGraphRawFormat))
		p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), include)
		require.NoError(t, err)
		return p
	}
	p := read(raw, false)
	assert.Empty(t, p.Warnings)
	assert.Equal(t, append([]string{fmt.Sprintf("person:%d", lee.ID)}, refs[:7]...), p.CardRefs)
	assert.Equal(t, 8, p.InternalCount)
	assert.Equal(t, 1, p.Overflow)
	assert.Equal(t, 1, p.Excluded.DeclinedGuests)
	require.Len(t, p.External, 1)
	assert.Equal(t, "Lee", p.External[0].DisplayName)
	assert.Equal(t, 1, p.External[0].Selection)
	require.Len(t, p.Internal, 8)
	assert.Equal(t, "tentative", p.Internal[0].RSVP)
	assert.Equal(t, refs, read(raw, true).CardRefs)
	assert.Equal(t, "declined_by_owner", read(strings.Replace(raw, `"accepted"`, `"declined"`, 1), false).Skipped)
	assert.Equal(t, []string{"unknown_all_day"}, read(strings.Replace(raw, `"isAllDay":false,`, "", 1), false).Warnings)
}

func TestPrepareMeetingOccurrence(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	data, master := calendarFixture(t, st, "weekly", `{"id":"weekly","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3"]}`)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "alias@team.example", "manual"))
	_, cancel := calendarFixture(t, st, "cancel", `{"id":"cancel","status":"cancelled","recurringEventId":"weekly","originalStartTime":{"dateTime":"2027-03-09T17:00:00Z"}}`)
	_, single := calendarFixture(t, st, "single", `{"id":"single","status":"cancelled"}`)
	_, day := calendarFixture(t, st, "day", `{"id":"day","start":{"date":"2027-03-03"},"end":{"date":"2027-03-04"},"attendees":[{"self":true,"responseStatus":"declined"}]}`)
	calendarFixture(t, st, "edit", `{"id":"edit","recurringEventId":"weekly","originalStartTime":{"dateTime":"2027-03-16T17:00:00Z"},"start":{"dateTime":"2027-03-16T18:00:00Z"},"end":{"dateTime":"2027-03-16T19:00:00Z"},"attendees":[{"email":"ALIAS@team.example","responseStatus":"declined"}]}`)
	for _, tc := range []struct {
		id          int64
		key, reason string
	}{
		{single, "", "cancelled"}, {cancel, "", "cancelled"}, {master, "@20270309T170000Z", "cancelled"}, {day, "", "all_day"}, {master, "@20270316T170000Z", "declined_by_owner"},
	} {
		p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d%s", tc.id, tc.key), false)
		require.NoError(t, err)
		assert.Equal(t, tc.reason, p.Skipped)
		assert.Empty(t, p.CardRefs)
	}
	_, err := st.PrepareMeetingContext(sourcescope.WithSourceIDs(ctx, []int64{data.Message.SourceID + 1}), fmt.Sprintf("evt:%d", single), false)
	assert.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	_, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270310T170000Z", cancel), false)
	assert.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	_, err = st.PrepareMeetingContext(ctx, "msg:1", false)
	assert.ErrorIs(t, err, ErrInvalidActivityRequest)
	p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270302T170000Z", master), false)
	require.NoError(t, err)
	assert.Equal(t, "no_eligible_people", p.Decision)
	assert.Equal(t, []string{"unknown_owner_response"}, p.Warnings)
}

func TestPrepareMeetingIdentities(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	data, id := calendarFixture(t, st, "identities", `{"id":"identities","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},
 "organizer":{"email":"guest@sub.team.example"},
 "attendees":[{"email":"me@other.example"},{"email":"colleague@team.example"},{"email":"guest@sub.team.example","responseStatus":"needsAction"},{"email":"GUEST@sub.team.example"},{"email":"room@team.example","resource":true},{},{"email":"observed@outside.example"},{"email":"unknown@outside.example"},{"email":"conflict@outside.example"},{"email":"self@outside.example","self":true}]}`)
	ctx := t.Context()
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	add := func(p *Person, email string) {
		t.Helper()
		_, err := st.AddPersonContactPointContext(ctx, p.ID, PersonContactPointInput{AddressKind: ContactAddressEmail, OriginalValue: email, Envelope: ValueEnvelopeInput{Source: ProvenanceUser}})
		require.NoError(t, err)
	}
	add(prepPerson(t, st, "me@team.example"), "me@other.example")
	add(prepPerson(t, st, "other@outside.example"), "conflict@outside.example")
	prepPerson(t, st, "conflict@outside.example")
	guest := prepPerson(t, st, "colleague@team.example")
	add(guest, "guest@sub.team.example")
	_, err := st.EnsureParticipantContext(ctx, "observed@outside.example", "Observed", "outside.example")
	require.NoError(t, err)
	ref := fmt.Sprintf("evt:%d", id)
	p, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, MeetingPrepExclusions{Owners: 2, Duplicates: 2, Rooms: 1, MissingAddresses: 1}, p.Excluded)
	assert.Empty(t, p.Internal)
	require.Len(t, p.External, 4)
	assert.Equal(t, "ambiguous", p.External[3].Match)
	assert.Equal(t, "organizer", p.External[0].Role)
	assert.Equal(t, "needs_action", p.External[0].RSVP)
	assert.Equal(t, "observed_only", p.External[1].Match)
	assert.Equal(t, "unknown", p.External[2].Match)
	assert.Equal(t, []string{fmt.Sprintf("person:%d", guest.ID)}, p.CardRefs)
	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:team\r\nDTSTART:20270302T170000Z\r\nDTEND:20270302T180000Z\r\nATTENDEE;CN=Pat;PARTSTAT=TENTATIVE:mailto:colleague@team.example\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(ics), rawFormatICS))
	team, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "internal_only", team.Decision)
	assert.Equal(t, p.CardRefs, team.CardRefs)
	require.Len(t, team.Internal, 1)
	assert.Equal(t, "Pat", team.Internal[0].DisplayName)
}
