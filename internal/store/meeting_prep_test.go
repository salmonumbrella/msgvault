package store

import (
	"bytes"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/sourcescope"
)

func TestPrepareMeetingGraphPriority(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	data, id := calendarFixture(t, st, "graph", calendarRaw)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	var attendees, refs []string
	for i := range 8 {
		email := fmt.Sprintf("guest%d@team.example", i)
		refs = append(refs, fmt.Sprintf("person:%d", inferencePerson(t, st, email).ID))
		attendees = append(attendees, fmt.Sprintf(`{"emailAddress":{"address":%q},"status":{"response":"tentativelyAccepted"}}`, email))
	}
	lee := inferencePerson(t, st, "lee@outside.example")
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
	withAlias := strings.Replace(raw, `"attendees":[`, `"attendees":[{"emailAddress":{"address":"me@team.example"},"status":{"response":"declined"}},`, 1)
	assert.Equal(t, p.CardRefs, read(withAlias, false).CardRefs)
	organizer := read(strings.Replace(withAlias, `"accepted"`, `"organizer"`, 1), false)
	assert.Empty(t, organizer.Warnings)
	assert.Equal(t, "internal_only", organizer.Decision)
	assert.Equal(t, 2, organizer.Excluded.Owners)
	assert.Equal(t, refs, organizer.CardRefs)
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

func TestPrepareMeetingGraphCancelledOccurrence(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	_, id := calendarFixture(t, st, "weekly", calendarRaw)
	const raw = `{"id":"weekly","type":"seriesMaster","isAllDay":false,
	"start":{"dateTime":"2027-03-09T14:00:00","timeZone":"UTC"},
	"end":{"dateTime":"2027-03-09T14:30:00","timeZone":"UTC"},
	"originalStartTimeZone":"Eastern Standard Time",
	"recurrence":{"pattern":{"type":"weekly","interval":1,"daysOfWeek":["tuesday"]},
	"range":{"type":"numbered","numberOfOccurrences":2,"recurrenceTimeZone":"Eastern Standard Time"}}}`
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(raw), calevent.MSGraphRawFormat))
	ref := fmt.Sprintf("evt:%d@20270316T130000Z", id)
	_, err := st.GetCalendarOccurrenceContext(ctx, ref)
	require.NoError(t, err)

	updated := strings.TrimSuffix(raw, "}") + `,"cancelledOccurrences":["OID.weekly.2027-03-16","OID.weekly.2027-03-23"]}`
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(updated), calevent.MSGraphRawFormat))
	p, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "skipped", p.Decision)
	assert.Equal(t, "cancelled", p.Skipped)
	_, err = st.GetCalendarOccurrenceContext(ctx, ref)
	assert.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)

	p, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270309T140000Z", id), false)
	require.NoError(t, err)
	assert.Empty(t, p.Skipped)
	for _, key := range []string{"20270316T140000Z", "20270323T130000Z"} {
		_, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@%s", id, key), false)
		assert.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	}
}

func TestPrepareMeetingCancelledSeries(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	const raw = `{"id":"weekly","status":"confirmed","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=2"]}`
	_, id := calendarFixture(t, st, "weekly", raw)
	ref := fmt.Sprintf("evt:%d@20270309T170000Z", id)
	_, err := st.GetCalendarOccurrenceContext(ctx, ref)
	require.NoError(t, err)

	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(strings.Replace(raw, "confirmed", "cancelled", 1)), "gcal_json"))
	p, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, ref, p.Ref)
	assert.Equal(t, "skipped", p.Decision)
	assert.Equal(t, "cancelled", p.Skipped)
	_, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270316T170000Z", id), false)
	assert.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	_, err = st.GetCalendarOccurrenceContext(ctx, ref)
	assert.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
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
	add(inferencePerson(t, st, "me@team.example"), "me@other.example")
	add(inferencePerson(t, st, "other@outside.example"), "conflict@outside.example")
	inferencePerson(t, st, "conflict@outside.example")
	guest := inferencePerson(t, st, "colleague@team.example")
	add(guest, "guest@sub.team.example")
	_, err := st.EnsureParticipantContext(ctx, "observed@outside.example", "Observed", "outside.example")
	require.NoError(t, err)
	ref := fmt.Sprintf("evt:%d", id)
	p, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, MeetingPrepExclusions{Owners: 1, Duplicates: 2, Rooms: 1, MissingAddresses: 1}, p.Excluded)
	assert.Empty(t, p.Internal)
	require.Len(t, p.External, 5)
	assert.Equal(t, "self@outside.example", p.External[4].Email)
	assert.Equal(t, "ambiguous", p.External[3].Match)
	assert.Equal(t, "organizer", p.External[0].Role)
	assert.Equal(t, "needs_action", p.External[0].RSVP)
	assert.Equal(t, "observed_only", p.External[1].Match)
	assert.Equal(t, "unknown", p.External[2].Match)
	assert.Equal(t, []string{fmt.Sprintf("person:%d", guest.ID)}, p.CardRefs)
	ordered, err := st.PrepareMeetingContext(ctx, ref, true)
	require.NoError(t, err)
	assert.Equal(t, p, ordered)

	ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:team\r\nDTSTART:20270302T170000Z\r\nDTEND:20270302T180000Z\r\nATTENDEE;CN=Pat;PARTSTAT=TENTATIVE:mailto:colleague@team.example\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(ics), rawFormatICS))
	team, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "internal_only", team.Decision)
	assert.Equal(t, p.CardRefs, team.CardRefs)
	require.Len(t, team.Internal, 1)
	assert.Equal(t, "Pat", team.Internal[0].DisplayName)
}

func TestPrepareMeetingOwnerEvidence(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	data, id := calendarFixture(t, st, "owner", calendarRaw)
	owner := inferencePerson(t, st, "alias@outside.example")
	for _, email := range []string{"me@team.example", "shared@outside.example"} {
		_, err := st.AddPersonContactPointContext(ctx, owner.ID, PersonContactPointInput{AddressKind: ContactAddressEmail, OriginalValue: email, Envelope: ValueEnvelopeInput{Source: ProvenanceUser}})
		require.NoError(t, err)
	}
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	inferencePerson(t, st, "shared@outside.example")
	subscriber := inferencePerson(t, st, "host@outside.example")
	read := func(attendees string) MeetingPrep {
		t.Helper()
		raw := fmt.Sprintf(`{"id":"owner","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"attendees":[%s]}`, attendees)
		require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(raw), "gcal_json"))
		p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d", id), false)
		require.NoError(t, err)
		return p
	}
	const alias = `{"email":"alias@outside.example","responseStatus":"declined"}`
	const accepted = `{"email":"me@team.example","responseStatus":"accepted"}`
	assert.Equal(t, "declined_by_owner", read(alias).Skipped)
	p := read(`{"email":"alias@outside.example","responseStatus":"accepted"}`)
	assert.Equal(t, "no_eligible_people", p.Decision)
	assert.Empty(t, p.Warnings)
	p = read(accepted + `,{"email":"shared@outside.example","responseStatus":"declined"},{"email":"host@outside.example","self":true,"responseStatus":"declined"}`)
	assert.Equal(t, "no_eligible_people", p.Decision)
	assert.Equal(t, 2, p.Excluded.DeclinedGuests)
	assert.Empty(t, p.Warnings)
	p = read(accepted + `,{"email":"host@outside.example","self":true,"responseStatus":"accepted"}`)
	assert.Equal(t, []string{fmt.Sprintf("person:%d", subscriber.ID)}, p.CardRefs)
	const self = `{"email":"me@team.example","self":true,"responseStatus":"accepted"}`
	for _, rows := range []string{self + "," + alias, alias + "," + self} {
		p = read(rows)
		assert.Equal(t, "no_eligible_people", p.Decision)
		assert.Equal(t, 2, p.Excluded.Owners)
		assert.Empty(t, p.Warnings)
	}
	assert.Equal(t, "declined_by_owner", read(alias+`,{"email":"me@team.example","self":true}`).Skipped)
}

func TestPrepareMeetingICSOwnerResponse(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	data, id := calendarFixture(t, st, "ics", calendarRaw)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	ref := fmt.Sprintf("evt:%d", id)
	for _, param := range []string{"", ";PARTSTAT=NEEDS-ACTION"} {
		ics := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:ics\r\nDTSTART:20270302T170000Z\r\nDTEND:20270302T180000Z\r\nATTENDEE" + param + ":mailto:me@team.example\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
		require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(ics), rawFormatICS))
		occ, err := st.GetCalendarOccurrenceContext(t.Context(), ref)
		require.NoError(t, err)
		require.Len(t, occ.Attendees, 1)
		assert.Equal(t, "needs_action", occ.Attendees[0].RSVP)
		p, err := st.PrepareMeetingContext(t.Context(), ref, false)
		require.NoError(t, err)
		assert.Equal(t, "no_eligible_people", p.Decision)
		if param == "" {
			assert.Equal(t, []string{"unknown_owner_response"}, p.Warnings)
		} else {
			assert.Empty(t, p.Warnings)
		}
	}
}

func TestPrepareMeetingReadsOnlyRelatedLinks(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	participant := func(email string) int64 {
		t.Helper()
		id, err := st.EnsureParticipantContext(t.Context(), email, "Guest", "example.com")
		require.NoError(t, err)
		return id
	}
	_, err := st.LinkParticipants(participant("unrelated@example.com"), participant("other@example.com"))
	require.NoError(t, err)
	_, err = st.LinkParticipants(participant("person@example.com"), participant("alias@example.com"))
	require.NoError(t, err)
	_, first := calendarFixture(t, st, "first", calendarRaw)
	_, second := calendarFixture(t, st, "second", strings.ReplaceAll(strings.ReplaceAll(calendarRaw, "event-example", "second"), "PERSON@", "ALIAS@"))
	orig := buildAdjacency
	t.Cleanup(func() { buildAdjacency = orig })
	var sizes []int
	buildAdjacency = func(edges []linkEdge) map[int64][]int64 {
		sizes = append(sizes, len(edges))
		return orig(edges)
	}
	for _, id := range []int64{first, second} {
		p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), false)
		require.NoError(t, err)
		require.Len(t, p.External, 1)
		assert.Equal(t, "observed_only", p.External[0].Match)
	}
	assert.Equal(t, []int{1, 1}, sizes)
}

func meetingSQLTrace(t *testing.T) *bytes.Buffer {
	t.Helper()
	var trace bytes.Buffer
	previous := slog.Default()
	ConfigureSQLLogging(SQLLogOptions{FullTrace: true, SlowMs: -1})
	slog.SetDefault(slog.New(slog.NewJSONHandler(&trace, nil)))
	t.Cleanup(func() {
		slog.SetDefault(previous)
		ConfigureSQLLogging(SQLLogOptions{})
	})
	return &trace
}

func TestPrepareMeetingBatchesContactReads(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	var guests []calevent.Attendee
	for _, email := range []string{"one@example.com", "two@example.com", "three@example.com", "away@example.com"} {
		inferencePerson(t, st, email)
		guests = append(guests, calevent.Attendee{Email: email})
	}
	guests[3].RSVP = "declined"
	trace := meetingSQLTrace(t)
	reads := func(n int) int {
		t.Helper()
		trace.Reset()
		var excluded MeetingPrepExclusions
		_, matches := excluded.guestCandidates(guests[:n], func(calevent.Attendee) bool { return false })
		_, err := st.meetingGuestMatches(ctx, matches, map[string]bool{"me@team.example": true})
		require.NoError(t, err)
		assert.Len(t, matches, n+1)
		for _, guest := range guests[:n] {
			require.Len(t, matches[guest.Email].people, 1)
		}
		return strings.Count(trace.String(), `"msg":"sql"`)
	}
	one := reads(1)
	require.Positive(t, one)
	inferencePerson(t, st, "unrelated@example.com")
	assert.Equal(t, one, reads(1))
	assert.Equal(t, one, reads(len(guests)))
}

func TestPrepareMeetingServiceContacts(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	for _, name := range []string{"First", "Second", "Unrelated"} {
		person := inferencePerson(t, st, strings.ToLower(name)+"@primary.example")
		_, err := st.AddPersonContactPointContext(ctx, person.ID, PersonContactPointInput{
			AddressKind: ContactAddressEmail, ServiceSlug: new("matrix"), ScopeKind: new("server"),
			ScopeValue: new("matrix.example.com"), OriginalValue: name + "@Example.com",
			Envelope: ValueEnvelopeInput{Source: ProvenanceUser},
		})
		require.NoError(t, err)
	}
	for _, name := range []string{"first", "second"} {
		email := name + "@example.com"
		points := []personCreateContactPoint{{kind: ContactAddressEmail, normalized: email, value: email}}
		require.NoError(t, st.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
			formatted, err := st.loadServiceFormattedContactOwnersTx(ctx, tx, points)
			if err != nil {
				return err
			}
			assert.Len(t, formatted.persons, 1)
			assert.Len(t, formatted.persons[serviceFormattedContactKey(ContactAddressEmail, email)], 1)
			return nil
		}))
		card, err := st.ResolveEmailMatchesContext(ctx, email)
		require.NoError(t, err)
		require.Len(t, card.PersonIDs, 1)
		assert.Empty(t, card.ParticipantIDs)
		raw := strings.NewReplacer("event-example", name, "PERSON@EXAMPLE.COM", email).Replace(calendarRaw)
		_, id := calendarFixture(t, st, name, raw)
		// Google preparation needs only the projection, even when the
		// archived payload can no longer be decompressed.
		_, err = st.db.ExecContext(ctx, "UPDATE message_raw SET raw_data = ?, compression = 'zlib' WHERE message_id = ?", []byte("broken"), id)
		require.NoError(t, err)
		p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d", id), false)
		require.NoError(t, err)
		assert.Equal(t, []string{fmt.Sprintf("person:%d", card.PersonIDs[0])}, p.CardRefs)
	}
}

func meetingInvitation(attendees []string) string {
	return fmt.Sprintf(`{"id":"event-example","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"attendees":[%s]}`, strings.Join(attendees, ","))
}

func TestPrepareMeetingGoogleCalendarSelf(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	guest := inferencePerson(t, st, "person@example.com")
	for _, tc := range []struct {
		calendar, config string
		primary          bool
	}{
		{"alias@team.example", `{"account_email":"me@team.example","calendar_id":"alias@team.example","primary":true,"access_role":"owner"}`, true},
		{"shared@team.example", `{"account_email":"me@team.example","calendar_id":"shared@team.example","access_role":"reader"}`, false},
	} {
		raw := meetingInvitation([]string{
			fmt.Sprintf(`{"email":%q,"self":true,"responseStatus":"declined"}`, tc.calendar),
			`{"email":"person@example.com","responseStatus":"accepted"}`,
		})
		data, id := calendarFixture(t, st, "event-example", raw, tc.calendar)
		require.NoError(t, st.UpdateSourceSyncConfig(t.Context(), data.Message.SourceID, tc.config))
		require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
		p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), false)
		require.NoError(t, err)
		if tc.primary {
			assert.Equal(t, "declined_by_owner", p.Skipped)
			assert.Empty(t, p.CardRefs)
		} else {
			assert.Equal(t, "prepare", p.Decision)
			assert.Equal(t, 1, p.Excluded.DeclinedGuests)
			assert.Equal(t, []string{fmt.Sprintf("person:%d", guest.ID)}, p.CardRefs)
		}
	}
}

func TestPrepareMeetingICSGuestResponses(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	_, id := calendarFixture(t, st, "ics", calendarRaw)
	const raw = "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:ics\r\nDTSTART:20270302T170000Z\r\nDTEND:20270302T180000Z\r\n" +
		"ATTENDEE:mailto:missing@example.com\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:pending@example.com\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(raw), rawFormatICS))
	p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), false)
	require.NoError(t, err)
	replies := map[string]string{}
	for _, g := range p.External {
		replies[g.Email] = g.RSVP
	}
	assert.Equal(t, map[string]string{"missing@example.com": "unknown", "pending@example.com": "needs_action"}, replies)
}

func TestPrepareMeetingAliasInvitationOrder(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	first := inferencePerson(t, st, "first@team.example")
	_, err := st.AddPersonContactPointContext(t.Context(), first.ID, PersonContactPointInput{
		AddressKind: ContactAddressEmail, OriginalValue: "alias@outside.example", Envelope: ValueEnvelopeInput{Source: ProvenanceUser},
	})
	require.NoError(t, err)
	attendees := []string{`{"email":"first@team.example"}`}
	var refs []string
	for i := range 8 {
		email := fmt.Sprintf("guest%d@outside.example", i)
		refs = append(refs, fmt.Sprintf("person:%d", inferencePerson(t, st, email).ID))
		attendees = append(attendees, fmt.Sprintf(`{"email":%q}`, email))
	}
	attendees = append(attendees, `{"email":"alias@outside.example"}`)
	data, id := calendarFixture(t, st, "event-example", meetingInvitation(attendees))
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	for _, include := range []bool{false, true} {
		p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), include)
		require.NoError(t, err)
		assert.Equal(t, 1, p.Excluded.Duplicates)
		assert.Equal(t, 1, p.Overflow)
		assert.Empty(t, p.Internal)
		require.Len(t, p.External, 9)
		if include {
			assert.Equal(t, append([]string{fmt.Sprintf("person:%d", first.ID)}, refs[:7]...), p.CardRefs)
			assert.Equal(t, "alias@outside.example", p.External[0].Email)
			assert.Equal(t, 1, p.External[0].Selection)
		} else {
			assert.Equal(t, refs, p.CardRefs)
		}
	}
}

func TestPrepareMeetingBatchesOwnerReads(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	owner := inferencePerson(t, st, "account@team.example")
	_, err := st.AddPersonContactPointContext(t.Context(), owner.ID, PersonContactPointInput{
		AddressKind: ContactAddressEmail, OriginalValue: "z@outside.example", Envelope: ValueEnvelopeInput{Source: ProvenanceUser},
	})
	require.NoError(t, err)
	// Only the owner has a participant binding. The curated alias sorts
	// into the next address batch and must still be excluded.
	attendees := []string{`{"email":"z@outside.example","responseStatus":"accepted"}`}
	for i := range 500 {
		attendees = append(attendees, fmt.Sprintf(`{"email":"guest%d@example.com"}`, i))
	}
	data, id := calendarFixture(t, st, "event-example", meetingInvitation(attendees))
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "account@team.example", "manual"))
	trace := meetingSQLTrace(t)
	p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), false)
	require.NoError(t, err)
	assert.Equal(t, 1, p.Excluded.Owners)
	assert.Len(t, p.External, 500)
	assert.Empty(t, p.CardRefs)
	assert.Equal(t, 1, strings.Count(strings.ToLower(trace.String()), "person_participants"))
}
