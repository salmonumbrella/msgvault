package store

import (
	"bytes"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/sourcescope"
)

func meetingGraphFixture(t *testing.T, st *Store, key, raw string) int64 {
	t.Helper()
	src, err := st.GetOrCreateSource("mscalendar", "me@team.example/cal-own")
	require.NoError(t, err)
	require.NoError(t, st.UpdateSourceSyncConfig(t.Context(), src.ID, `{"account_email":"me@team.example","calendar_id":"cal-own","time_zone":"UTC","primary":true}`))
	require.NoError(t, st.AddAccountIdentity(src.ID, "me@team.example", "manual"))
	id, err := st.PersistMessageContext(t.Context(), &MessagePersistData{
		Message:      &Message{SourceID: src.ID, SourceMessageID: key, MessageType: "calendar_event"},
		Conversation: &ConversationPersistData{SourceConversationID: "event:" + key, ConversationType: "calendar"},
		RawMIME:      []byte(raw), RawFormat: calevent.MSGraphRawFormat,
		Metadata: &sql.NullString{String: `{"account_email":"me@team.example","calendar_id":"cal-own","time_zone":"UTC","all_day":false}`, Valid: true},
	})
	require.NoError(t, err)
	return id
}

func TestPrepareMeetingGraphPriority(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	var attendees, refs []string
	for i := range 8 {
		email := fmt.Sprintf("guest%d@team.example", i)
		refs = append(refs, fmt.Sprintf("person:%d", inferencePerson(t, st, email).ID))
		attendees = append(attendees, fmt.Sprintf(`{"emailAddress":{"address":%q},"status":{"response":"tentativelyAccepted"}}`, email))
	}
	lee := inferencePerson(t, st, "lee@outside.example")
	attendees = append(attendees, `{"emailAddress":{"address":"away@outside.example"},"status":{"response":"declined"}}`)
	raw := fmt.Sprintf(`{"id":"graph","start":{"dateTime":"2027-03-02T17:00:00","timeZone":"UTC"},"end":{"dateTime":"2027-03-02T18:00:00","timeZone":"UTC"},"isAllDay":false,"responseStatus":{"response":"accepted"},"attendees":[%s],"organizer":{"emailAddress":{"name":"Lee","address":"lee@outside.example"}}}`, strings.Join(attendees, ","))
	id := meetingGraphFixture(t, st, "graph", raw)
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
	assert.Equal(t, "Example", p.Internal[0].DisplayName)
	assert.Equal(t, "Example", p.Internal[7].DisplayName)
	assert.Zero(t, p.Internal[7].Selection)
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
	nullFlag := strings.Replace(raw, `"isAllDay":false`, `"isAllDay":null`, 1)
	assert.Equal(t, []string{"unknown_all_day"}, read(nullFlag, false).Warnings)
}

func TestPrepareMeetingOccurrence(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	data, master := calendarFixture(t, st, "weekly", `{"id":"weekly","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3"]}`)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "alias@team.example", "manual"))
	_, cancel := calendarFixture(t, st, "cancel", `{"id":"cancel","status":"cancelled","recurringEventId":"weekly","originalStartTime":{"dateTime":"2027-03-09T17:00:00Z"}}`)
	_, single := calendarFixture(t, st, "single", `{"id":"single","status":"cancelled","attendees":[{"email":"person@example.com"}]}`)
	_, day := calendarFixture(t, st, "day", `{"id":"day","start":{"date":"2027-03-03"},"end":{"date":"2027-03-04"},"attendees":[{"self":true,"responseStatus":"declined"}]}`)
	calendarFixture(t, st, "edit", `{"id":"edit","recurringEventId":"weekly","originalStartTime":{"dateTime":"2027-03-16T17:00:00Z"},"start":{"dateTime":"2027-03-16T18:00:00Z"},"end":{"dateTime":"2027-03-16T19:00:00Z"},"attendees":[{"email":"ALIAS@team.example","responseStatus":"declined"}]}`)
	// Only the master and requested edit should consume the read budget.
	ref, err := ParseMeetingLinkRef(fmt.Sprintf("evt:%d@20270309T170000Z", master))
	require.NoError(t, err)
	budget := 2
	key, err := st.meetingOccurrenceKey(ctx, endpointFromRef(ref), &budget)
	require.NoError(t, err)
	assert.Equal(t, cancel, key.ID)

	for _, tc := range []struct {
		id          int64
		key, reason string
	}{
		{cancel, "", "cancelled"}, {master, "@20270309T170000Z", "cancelled"}, {day, "", "all_day"}, {master, "@20270316T170000Z", "declined_by_owner"},
	} {
		p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d%s", tc.id, tc.key), false)
		require.NoError(t, err)
		assert.Equal(t, tc.reason, p.Skipped)
		assert.Empty(t, p.CardRefs)
	}
	_, err = st.PrepareMeetingContext(sourcescope.WithSourceIDs(ctx, []int64{data.Message.SourceID + 1}), fmt.Sprintf("evt:%d", single), false)
	require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	_, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270310T170000Z", cancel), false)
	require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	_, err = st.PrepareMeetingContext(ctx, "msg:1", false)
	require.ErrorIs(t, err, ErrInvalidActivityRequest)
	p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270302T170000Z", master), false)
	require.NoError(t, err)
	assert.Equal(t, "no_eligible_people", p.Decision)
	assert.Equal(t, []string{"unknown_owner_response"}, p.Warnings)

	t.Run("standalone cancellation", func(t *testing.T) {
		reader := &calendarQueryReader{SQLReader: st.db.DB}
		ctx := WithReadSnapshotReaderContext(t.Context(), st.db.DB, reader)
		ref := fmt.Sprintf("evt:%d", single)
		parsed, err := ParseMeetingLinkRef(ref)
		require.NoError(t, err)
		budget := 1
		_, err = st.meetingOccurrenceKey(ctx, endpointFromRef(parsed), &budget)
		require.NoError(t, err)
		keyReads := len(reader.queries)
		reader.queries = nil
		p, err := st.PrepareMeetingContext(ctx, ref, false)
		require.NoError(t, err)
		assert.Equal(t, "cancelled", p.Skipped)
		assert.Empty(t, p.CardRefs)
		// The mailbox is the only additional read before a cancellation decision.
		assert.LessOrEqual(t, len(reader.queries), keyReads+1)
	})

	t.Run("all-day series", func(t *testing.T) {
		_, id := calendarFixture(t, st, "day-series", `{"id":"day-series","start":{"date":"2027-03-03"},"end":{"date":"2027-03-04"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3"]}`)
		var cancellations []int64
		for _, date := range []string{"2027-03-10", "2027-03-17"} {
			_, cancel := calendarFixture(t, st, date, fmt.Sprintf(`{"id":%q,"recurringEventId":"day-series","status":"cancelled","originalStartTime":{"date":%q}}`, date, date))
			cancellations = append(cancellations, cancel)
		}
		ref, err := ParseMeetingLinkRef(fmt.Sprintf("evt:%d@20270310", id))
		require.NoError(t, err)
		budget := 2
		key, err := st.meetingOccurrenceKey(t.Context(), endpointFromRef(ref), &budget)
		require.NoError(t, err)
		assert.Equal(t, cancellations[0], key.ID)

		reader := &calendarQueryReader{SQLReader: st.db.DB}
		ctx := WithReadSnapshotReaderContext(t.Context(), st.db.DB, reader)
		p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270303", id), false)
		require.NoError(t, err)
		assert.Equal(t, "all_day", p.Skipped)
		queries := strings.Join(reader.queries, "\n")
		assert.Equal(t, 1, strings.Count(queries, "sync_config"))
		assert.NotContains(t, queries, "message_raw")
	})
}

func TestPrepareMeetingGraphCancelledOccurrence(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	const raw = `{"id":"weekly","type":"seriesMaster","isAllDay":false,
	"start":{"dateTime":"2027-03-09T14:00:00","timeZone":"UTC"},
	"end":{"dateTime":"2027-03-09T14:30:00","timeZone":"UTC"},
	"originalStartTimeZone":"Eastern Standard Time",
	"recurrence":{"pattern":{"type":"weekly","interval":1,"daysOfWeek":["tuesday"]},
	"range":{"type":"numbered","numberOfOccurrences":2,"recurrenceTimeZone":"Eastern Standard Time"}}}`
	id := meetingGraphFixture(t, st, "weekly", raw)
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
	require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)

	p, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270309T140000Z", id), false)
	require.NoError(t, err)
	assert.Empty(t, p.Skipped)
	for _, key := range []string{"20270316T140000Z", "20270323T130000Z"} {
		_, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@%s", id, key), false)
		require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	}
}

func TestPrepareMeetingCancelledSeries(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	const raw = `{"id":"weekly","status":"confirmed","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=2"]}`
	data, id := calendarFixture(t, st, "weekly", raw)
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
	require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	require.NoError(t, st.MarkMessagesDeletedBatch(ctx, data.Message.SourceID, []string{"weekly"}))
	p, err = st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "cancelled", p.Skipped)
	_, err = st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d@20270316T170000Z", id), false)
	require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
	_, err = st.GetCalendarOccurrenceContext(ctx, ref)
	require.ErrorIs(t, err, ErrCalendarOccurrenceNotFound)
}

func TestPrepareMeetingIdentities(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	attendees := []string{`{"email":"me@other.example"}`, `{"email":"colleague@team.example"}`}
	// Put the external alias just beyond the card limit in external-first order.
	var refs []string
	for i := range 8 {
		email := fmt.Sprintf("guest%d@outside.example", i)
		refs = append(refs, fmt.Sprintf("person:%d", inferencePerson(t, st, email).ID))
		attendees = append(attendees, fmt.Sprintf(`{"email":%q}`, email))
	}
	attendees = append(attendees,
		`{"email":"guest@sub.team.example","responseStatus":"needsAction"}`,
		`{"email":"GUEST@sub.team.example"}`, `{"email":"room@team.example","resource":true}`, `{}`,
		`{"email":"observed@outside.example"}`, `{"email":"unknown@outside.example"}`,
		`{"email":"conflict@outside.example"}`, `{"email":"self@outside.example","self":true}`)
	raw := strings.Replace(meetingInvitation(attendees), `"attendees":`, `"organizer":{"email":"guest@sub.team.example"},"attendees":`, 1)
	data, id := calendarFixture(t, st, "event-example", raw)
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
	for _, include := range []bool{false, true} {
		p, err := st.PrepareMeetingContext(ctx, ref, include)
		require.NoError(t, err)
		assert.Equal(t, MeetingPrepExclusions{Owners: 1, Duplicates: 2, Rooms: 1, MissingAddresses: 1}, p.Excluded)
		assert.Empty(t, p.Internal)
		assert.Equal(t, 1, p.Overflow)
		require.Len(t, p.External, 13)
		assert.Equal(t, "self@outside.example", p.External[12].Email)
		assert.Equal(t, "ambiguous", p.External[11].Match)
		assert.Equal(t, "unknown", p.External[10].Match)
		assert.Equal(t, "observed_only", p.External[9].Match)
		alias := p.External[8]
		if include {
			assert.Equal(t, append([]string{fmt.Sprintf("person:%d", guest.ID)}, refs[:7]...), p.CardRefs)
			alias = p.External[0]
			assert.Equal(t, 1, alias.Selection)
		} else {
			assert.Equal(t, refs, p.CardRefs)
			assert.Zero(t, alias.Selection)
		}
		assert.Equal(t, "guest@sub.team.example", alias.Email)
		assert.Equal(t, "organizer", alias.Role)
		assert.Equal(t, "needs_action", alias.RSVP)
	}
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
	source := icsSource(t, st)
	require.NoError(t, st.AddAccountIdentity(source, "me@team.example", "manual"))
	pat := inferencePerson(t, st, "colleague@team.example")
	for i, param := range []string{"", ";PARTSTAT=NEEDS-ACTION"} {
		props := fmt.Sprintf("SEQUENCE:%d\r\nDTSTART:20270302T170000Z\r\nDURATION:PT1H\r\n", i) +
			"ATTENDEE" + param + ":mailto:me@team.example\r\n" +
			"ATTENDEE;CN=Pat;PARTSTAT=TENTATIVE:mailto:colleague@team.example\r\n" +
			"ATTENDEE:mailto:missing@team.example\r\nATTENDEE;PARTSTAT=NEEDS-ACTION:mailto:pending@team.example"
		_, err := importICalendarForTest(t, st, source, calendarDocument("REQUEST", props))
		require.NoError(t, err)
		ids := emailEvents(t, st, source)
		require.Len(t, ids, 1)
		p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", ids[0]), false)
		require.NoError(t, err)
		assert.Equal(t, "internal_only", p.Decision)
		assert.Equal(t, 1, p.Excluded.Owners)
		assert.Equal(t, []string{fmt.Sprintf("person:%d", pat.ID)}, p.CardRefs)
		require.Len(t, p.Internal, 3)
		assert.Equal(t, "Pat", p.Internal[0].DisplayName)
		replies := map[string]string{}
		for _, g := range p.Internal {
			replies[g.Email] = g.RSVP
		}
		assert.Equal(t, map[string]string{"colleague@team.example": "tentative", "missing@team.example": "unknown", "pending@team.example": "needs_action"}, replies)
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
	invited, alias := participant("person@example.com"), participant("alias@example.com")
	person, _, err := st.CreatePersonFromParticipantContext(t.Context(), alias)
	require.NoError(t, err)
	// Model an older archive with only the alias bound. LinkParticipants
	// would also bind the invited address and hide a missed traversal.
	_, err = st.db.ExecContext(t.Context(), st.Rebind(`INSERT INTO participant_links (participant_a, participant_b) VALUES (?, ?)`), invited, alias)
	require.NoError(t, err)
	_, id := calendarFixture(t, st, "event-example", calendarRaw)
	orig := buildAdjacency
	t.Cleanup(func() { buildAdjacency = orig })
	var read []linkEdge
	buildAdjacency = func(edges []linkEdge) map[int64][]int64 {
		read = append(read, edges...)
		return orig(edges)
	}
	p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), false)
	require.NoError(t, err)
	require.Len(t, p.External, 1)
	assert.Equal(t, "saved", p.External[0].Match)
	assert.Equal(t, []string{fmt.Sprintf("person:%d", person.ID)}, p.CardRefs)
	assert.Equal(t, []linkEdge{{a: invited, b: alias}}, read)
}

func meetingSQLTrace(t *testing.T) *bytes.Buffer {
	t.Helper()
	ConfigureSQLLogging(SQLLogOptions{FullTrace: true, SlowMs: -1})
	t.Cleanup(func() { ConfigureSQLLogging(SQLLogOptions{}) })
	return captureSlog(t)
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
	add := func(name string) int64 {
		t.Helper()
		person := inferencePerson(t, st, strings.ToLower(name)+"@primary.example")
		_, err := st.AddPersonContactPointContext(ctx, person.ID, PersonContactPointInput{
			AddressKind: ContactAddressEmail, ServiceSlug: new("matrix"), ScopeKind: new("server"),
			ScopeValue: new("matrix.example.com"), OriginalValue: name + "@Example.com",
			Envelope: ValueEnvelopeInput{Source: ProvenanceUser},
		})
		require.NoError(t, err)
		return person.ID
	}
	want := add("Person")
	add("Unrelated")
	add("René")
	_, id := calendarFixture(t, st, "event-example", calendarRaw)
	// Google preparation needs only the projection, even when the
	// archived payload can no longer be decompressed.
	_, err := st.db.ExecContext(ctx, "UPDATE message_raw SET raw_data = ?, compression = 'zlib' WHERE message_id = ?", []byte("broken"), id)
	require.NoError(t, err)
	p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d", id), false)
	require.NoError(t, err)
	assert.Equal(t, []string{fmt.Sprintf("person:%d", want)}, p.CardRefs)
	for _, n := range []int{500, 501, 1001} {
		// The saved address sorts last, including in each partial batch.
		matches := map[string]*personCreateMatches{"person@example.com": nil}
		for len(matches) < n {
			matches[fmt.Sprintf("guest%d@example.com", len(matches))] = nil
		}
		_, err := st.meetingGuestMatches(ctx, matches, nil)
		require.NoError(t, err)
		require.NotNil(t, matches["person@example.com"])
		assert.True(t, matches["person@example.com"].people[want])
		assert.Len(t, matches, n)

		// Measure candidates before Go normalization. Only the requested
		// address and the Unicode fallback should reach the caller.
		filter, args, err := st.serviceContactPredicate(ContactAddressEmail, slices.Collect(maps.Keys(matches)))
		require.NoError(t, err)
		var count int
		require.NoError(t, st.db.QueryRowContext(ctx,
			"SELECT COUNT(*) FROM person_contact_points WHERE "+filter, args...).Scan(&count))
		assert.Equal(t, 2, count)
	}

	for i, phone := range []string{"+1 (202) 555-0123", "+1 (202) 555-0199"} {
		person := inferencePerson(t, st, fmt.Sprintf("saved%d@example.com", i))
		_, err := st.AddPersonContactPointContext(ctx, person.ID, PersonContactPointInput{
			AddressKind: ContactAddressPhone, ServiceSlug: new("telegram"), OriginalValue: phone,
			Envelope: ValueEnvelopeInput{Source: ProvenanceUser},
		})
		require.NoError(t, err)
		id, err := st.EnsureParticipantContext(ctx, fmt.Sprintf("observed%d@example.com", i), "Observed", "example.com")
		require.NoError(t, err)
		_, err = st.RecordContactObservationContext(ctx, id, ParticipantContactObservationInput{
			AddressKind: ContactAddressPhone, ServiceSlug: new("telegram"), OriginalValue: phone,
			Envelope: ValueEnvelopeInput{Source: ProvenanceArchiveObservation},
		})
		require.NoError(t, err)
	}
	filter, args, err := st.serviceContactPredicate(ContactAddressPhone, []string{"+12025550123"})
	require.NoError(t, err)
	for _, table := range []string{"person_contact_points", "participant_contact_observations"} {
		var phone string
		var count int
		query := "SELECT COUNT(*), MIN(original_value) FROM " + table + " WHERE address_kind = 'phone' AND " + filter
		require.NoError(t, st.db.QueryRowContext(ctx, query, args...).Scan(&count, &phone))
		assert.Equal(t, 1, count)
		assert.Equal(t, "+1 (202) 555-0123", phone)
	}
}

func meetingInvitation(attendees []string) string {
	return fmt.Sprintf(`{"id":"event-example","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"attendees":[%s]}`, strings.Join(attendees, ","))
}

func TestPrepareMeetingSelfEvidence(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	raw := meetingInvitation([]string{
		`{"email":"alias@other.example","self":true,"responseStatus":"declined"}`,
		`{"email":"guest@other.example"}`,
	})
	data, id := calendarFixture(t, st, "event-example", raw)
	source := data.Message.SourceID
	require.NoError(t, st.AddAccountIdentity(source, "+12025550123", "manual"))
	read := func(config string) MeetingPrep {
		t.Helper()
		require.NoError(t, st.UpdateSourceSyncConfig(ctx, source, config))
		p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d", id), false)
		require.NoError(t, err)
		return p
	}
	assert.Equal(t, "declined_by_owner", read(`{}`).Skipped)
	assert.Equal(t, 1, read(`{"calendar_id":"shared@other.example"}`).Excluded.DeclinedGuests)

	require.NoError(t, st.AddAccountIdentity(source, "me@team.example", "manual"))
	assert.Equal(t, "declined_by_owner", read(`{}`).Skipped)
	withOwner := strings.Replace(raw, `"guest@other.example"`, `"me@team.example","responseStatus":"accepted"`, 1)
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(withOwner), "gcal_json"))
	assert.Equal(t, 1, read(`{}`).Excluded.DeclinedGuests)
	assert.Equal(t, 1, read(`{"calendar_id":"shared@other.example"}`).Excluded.DeclinedGuests)

	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(strings.Replace(raw, "declined", "accepted", 1)), "gcal_json"))
	const primary = `{"primary":true,"calendar_id":"alias@other.example","account_email":"me@team.example"}`
	p := read(primary)
	assert.Equal(t, 1, p.Excluded.Owners)
	require.Len(t, p.External, 1)
	assert.Equal(t, "guest@other.example", p.External[0].Email)
	require.NoError(t, st.AddAccountIdentity(source, "alias@other.example", "manual"))
	assert.Equal(t, "internal_only", read(primary).Decision)

	t.Run("primary and shared calendars", func(t *testing.T) {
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
	})
}

func TestPrepareMeetingStandalonePhoneOwner(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	_, err := st.CreateStandalonePersonContext(ctx, PersonCreateInput{
		Name:   "Owner",
		Emails: []PersonCreateContact{{Value: "alias@other.example"}},
		Phones: []PersonCreateContact{{Value: "+1 (202) 555-0123"}},
	})
	require.NoError(t, err)
	raw := meetingInvitation([]string{
		`{"email":"one@example.com"}`,
		`{"email":"alias@other.example","responseStatus":"accepted"}`,
	})
	data, id := calendarFixture(t, st, "event-example", raw)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "user2025550123", "manual"))
	ref := fmt.Sprintf("evt:%d", id)
	p, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Zero(t, p.Excluded.Owners)
	assert.Len(t, p.CardRefs, 1)

	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "2025550123", "manual"))
	declined := strings.Replace(raw, "accepted", "declined", 1)
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(declined), "gcal_json"))
	p, err = st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "prepare", p.Decision)
	assert.Equal(t, 1, p.Excluded.DeclinedGuests)

	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(raw), "gcal_json"))
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "+1 (202) 555-0123", "manual"))
	p, err = st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, 1, p.Excluded.Owners)
	require.Len(t, p.External, 1)
	assert.Equal(t, "one@example.com", p.External[0].Email)
	assert.Empty(t, p.CardRefs)
	assert.Empty(t, p.Warnings)
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(declined), "gcal_json"))
	p, err = st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "declined_by_owner", p.Skipped)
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

func TestPrepareMeetingAliasReplies(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	data, id := calendarFixture(t, st, "event-example", calendarRaw)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	guest := inferencePerson(t, st, "guest@outside.example")
	_, err := st.AddPersonContactPointContext(ctx, guest.ID, PersonContactPointInput{
		AddressKind: ContactAddressEmail, OriginalValue: "guest@team.example", Envelope: ValueEnvelopeInput{Source: ProvenanceUser},
	})
	require.NoError(t, err)
	for _, tc := range []struct{ internal, external string }{
		{"tentative", `{"email":"guest@outside.example"}`},
		{"declined", `{"email":"guest@outside.example","responseStatus":"needsAction"}`},
	} {
		work := fmt.Sprintf(`{"email":"guest@team.example","displayName":"Pat","responseStatus":%q}`, tc.internal)
		other := tc.external
		for _, pair := range [][]string{{work, other}, {other, work}} {
			require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(meetingInvitation(pair)), "gcal_json"))
			for _, include := range []bool{false, true} {
				p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d", id), include)
				require.NoError(t, err)
				assert.Equal(t, 1, p.Excluded.Duplicates)
				assert.Empty(t, p.Internal)
				if tc.internal == "declined" {
					assert.Equal(t, 1, p.Excluded.DeclinedGuests)
					assert.Equal(t, "no_eligible_people", p.Decision)
					assert.Empty(t, p.CardRefs)
					continue
				}
				require.Len(t, p.External, 1)
				assert.Equal(t, "guest@outside.example", p.External[0].Email)
				assert.Equal(t, "tentative", p.External[0].RSVP)
				assert.Equal(t, "Pat", p.External[0].DisplayName)
				assert.Equal(t, []string{fmt.Sprintf("person:%d", guest.ID)}, p.CardRefs)
			}
		}
	}

	t.Run("same address", func(t *testing.T) {
		const missing = `{"email":"PAT@team.example"}`
		const declined = `{"email":"away@example.com","responseStatus":"declined"}`
		for _, tc := range []struct{ status, want string }{
			{"tentative", "tentative"}, {"needsAction", "needs_action"}, {"declined", "declined"},
		} {
			known := fmt.Sprintf(`{"email":"pat@team.example","displayName":"Pat","responseStatus":%q}`, tc.status)
			for _, pair := range [][]string{{missing, known}, {known, missing}} {
				raw := meetingInvitation(append(pair, declined, declined))
				require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(raw), "gcal_json"))
				p, err := st.PrepareMeetingContext(t.Context(), fmt.Sprintf("evt:%d", id), false)
				require.NoError(t, err)
				assert.Equal(t, 2, p.Excluded.Duplicates)
				if tc.want == "declined" {
					assert.Empty(t, p.Internal)
					assert.Equal(t, 2, p.Excluded.DeclinedGuests)
					continue
				}
				assert.Equal(t, 1, p.Excluded.DeclinedGuests)
				require.Len(t, p.Internal, 1)
				assert.Equal(t, tc.want, p.Internal[0].RSVP)
				assert.Equal(t, "Pat", p.Internal[0].DisplayName)
				assert.Equal(t, "unknown", p.Internal[0].Match)
			}
		}
	})
}

func TestPrepareMeetingGraphMailboxSelf(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	const raw = `{"id":"invite","isAllDay":false,
	"start":{"dateTime":"2027-03-09T14:00:00","timeZone":"UTC"},
	"end":{"dateTime":"2027-03-09T14:30:00","timeZone":"UTC"},
	"attendees":[{"emailAddress":{"address":"me@team.example"},"status":{"response":"accepted"}}]}`
	id := meetingGraphFixture(t, st, "invite", raw)
	rows := calendarRows(t, st, id)
	require.Len(t, rows, 1)
	removed, err := st.RemoveAccountIdentityContext(ctx, rows[0].SourceID, "me@team.example")
	require.NoError(t, err)
	require.Equal(t, int64(1), removed)
	other, err := st.GetOrCreateSource("gcal", "other@example.com")
	require.NoError(t, err)
	require.NoError(t, st.AddAccountIdentity(other.ID, "other@example.com", "manual"))
	inferencePerson(t, st, "me@team.example")

	ref := fmt.Sprintf("evt:%d", id)
	p, err := st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, 1, p.Excluded.Owners)
	assert.Empty(t, p.CardRefs)
	assert.Empty(t, p.Warnings)

	declined := strings.Replace(raw, "accepted", "declined", 1)
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(declined), calevent.MSGraphRawFormat))
	p, err = st.PrepareMeetingContext(ctx, ref, false)
	require.NoError(t, err)
	assert.Equal(t, "declined_by_owner", p.Skipped)
}

func meetingGraphSeriesEdit(t *testing.T, st *Store) (int64, int64, string) {
	t.Helper()
	const master = `{"id":"weekly","type":"seriesMaster","isAllDay":false,"attendees":[{"emailAddress":{"address":"guest@example.com"}}],
 "start":{"dateTime":"2027-03-09T14:00:00","timeZone":"UTC"},
 "end":{"dateTime":"2027-03-09T14:30:00","timeZone":"UTC"},
 "recurrence":{"pattern":{"type":"weekly","interval":1,"daysOfWeek":["tuesday"]},
 "range":{"type":"numbered","numberOfOccurrences":2,"recurrenceTimeZone":"UTC"}}}`
	id := meetingGraphFixture(t, st, "weekly", master)
	edit := meetingGraphFixture(t, st, "edit", `{"id":"edit","type":"exception","seriesMasterId":"weekly","isAllDay":false,
 "originalStart":"2027-03-16T14:00:00Z","originalStartTimeZone":"UTC",
 "start":{"dateTime":"2027-03-16T15:00:00","timeZone":"UTC"},
 "end":{"dateTime":"2027-03-16T15:30:00","timeZone":"UTC"}}`)
	return id, edit, master
}

func TestPrepareMeetingActiveEditReads(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	_, graph, _ := meetingGraphSeriesEdit(t, st)
	calendarFixture(t, st, "series", `{"id":"series","start":{"dateTime":"2027-03-02T17:00:00Z"},"end":{"dateTime":"2027-03-02T18:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=2"],"attendees":[{"email":"guest@example.com"}]}`)
	_, google := calendarFixture(t, st, "moved", `{"id":"moved","recurringEventId":"series","originalStartTime":{"dateTime":"2027-03-09T17:00:00Z"},"start":{"dateTime":"2027-03-09T18:00:00Z"},"end":{"dateTime":"2027-03-09T19:00:00Z"}}`)
	source := icsSource(t, st)
	family := strings.Replace(string(calendarFamilyDocument()), "SUMMARY:Original series", "ATTENDEE:mailto:guest@example.com\r\nSUMMARY:Original series", 1)
	_, err := importICalendarForTest(t, st, source, []byte(family))
	require.NoError(t, err)
	ids := emailEvents(t, st, source)
	require.Len(t, ids, 2)

	for provider, id := range map[string]int64{"Google": google, "Graph": graph, "ICS": ids[1]} {
		t.Run(provider, func(t *testing.T) {
			reader := &calendarQueryReader{SQLReader: st.db.DB}
			ctx := WithReadSnapshotReaderContext(t.Context(), st.db.DB, reader)
			occ, err := st.calendarOccurrence(ctx, fmt.Sprintf("evt:%d", id), true)
			require.NoError(t, err)
			assert.Equal(t, id, occ.MessageID)
			// Read the direct edit and its series window once each.
			queries := strings.Join(reader.queries, "\n")
			assert.Equal(t, 2, strings.Count(queries, calendarEventSelect))
			assert.Equal(t, 2, strings.Count(queries, "FROM calendar_event_attendees"))
		})
	}
}

func TestPrepareMeetingGraphDeletedEdit(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	id, edit, master := meetingGraphSeriesEdit(t, st)
	ref := fmt.Sprintf("evt:%d", edit)
	occ, err := st.GetCalendarOccurrenceContext(ctx, ref)
	require.NoError(t, err)
	cancelled := strings.TrimSuffix(master, "}") + `,"cancelledOccurrences":["OID.weekly.2027-03-16"]}`
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(cancelled), calevent.MSGraphRawFormat))
	check := func(want string) {
		t.Helper()
		for _, r := range []string{ref, fmt.Sprintf("evt:%d@20270316T140000Z", id)} {
			p, err := st.PrepareMeetingContext(ctx, r, false)
			require.NoError(t, err)
			assert.Equal(t, want, p.Skipped, r)
			if want == "cancelled" {
				assert.Equal(t, "skipped", p.Decision, r)
				assert.Empty(t, p.CardRefs, r)
			}
		}
	}
	check("cancelled")
	require.NoError(t, st.MarkMessagesDeletedBatch(ctx, occ.SourceID, []string{"edit"}))
	check("cancelled")
	require.NoError(t, st.UpsertMessageRawWithFormat(id, []byte(master), calevent.MSGraphRawFormat))
	check("")
}

func TestPrepareMeetingObservedNames(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	ctx := t.Context()
	raw := meetingInvitation([]string{
		`{"email":"one@team.example"}`,
		`{"email":"two@team.example"}`,
		`{"email":"three@team.example","displayName":"Invited"}`,
	})
	data, id := calendarFixture(t, st, "event-example", raw)
	require.NoError(t, st.AddAccountIdentity(data.Message.SourceID, "me@team.example", "manual"))
	for _, name := range []string{"One", "Two", "Three"} {
		_, err := st.EnsureParticipantContext(ctx, strings.ToLower(name)+"@team.example", name, "team.example")
		require.NoError(t, err)
	}
	p, err := st.PrepareMeetingContext(ctx, fmt.Sprintf("evt:%d", id), false)
	require.NoError(t, err)
	require.Len(t, p.Internal, 3)
	for i, name := range []string{"One", "Two", "Invited"} {
		assert.Equal(t, "observed_only", p.Internal[i].Match)
		assert.Equal(t, name, p.Internal[i].DisplayName)
	}
	assert.Empty(t, p.CardRefs)
}
