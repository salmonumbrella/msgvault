package store

import (
	"encoding/json/v2"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/calevent"
	"go.kenn.io/msgvault/internal/search"
)

func TestICalendarRevisionPrecedence(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"sequence order", testICalendarCancelledDetailsRevisionOrder},
		{"older detail stamps", testICalendarCancelledDetailsStamp},
		{"equal and newer revisions", testICalendarEqualRevisionIgnored},
		{"cancellation tie", testICalendarCancellationWinsRevisionTie},
	} {
		t.Run(tc.name, tc.run)
	}
}

func testICalendarCancelledDetailsRevisionOrder(t *testing.T) {
	t.Helper()
	initial := calendarDocument("REQUEST", "SEQUENCE:1\r\nDTSTART:20270302T120000Z\r\nSUMMARY:Initial\r\nORGANIZER:mailto:organizer@example.com")
	updated := calendarDocument("REQUEST", "SEQUENCE:2\r\nDTSTART:20270302T140000Z\r\nSUMMARY:Updated\r\nORGANIZER:mailto:organizer@example.com")
	cancel := calendarDocument("CANCEL", "SEQUENCE:3\r\nSTATUS:CANCELLED\r\nORGANIZER:mailto:organizer@example.com")
	for _, order := range [][3]int{{0, 1, 2}, {1, 0, 2}, {1, 2, 0}} {
		t.Run(fmt.Sprintf("file-%d%d%d", order[0], order[1], order[2]), func(t *testing.T) {
			assertions, requirements := assert.New(t), require.New(t)
			st := newRFC822IDBackfillBackendStore(t)
			source := icsSource(t, st)
			items := [][]byte{initial, updated, cancel}
			for _, i := range order {
				_, err := importICalendarForTest(t, st, source, items[i])
				requirements.NoError(err)
			}
			ids := emailEvents(t, st, source)
			requirements.Len(ids, 1)
			row := calendarRows(t, st, ids[0])[0]
			assertions.Equal("cancelled", row.Event.Status)
			assertions.Equal("Updated", row.Subject)
			requirements.NotNil(row.Event.Start)
			assertions.Equal("2027-03-02T14:00:00Z", row.Event.Start.Format(time.RFC3339))
			stored, err := st.GetMessageRaw(ids[0])
			requirements.NoError(err)
			assertions.Equal(updated, stored)
		})
	}
	t.Run("cancellation arrives first", func(t *testing.T) {
		r := require.New(t)
		st := newRFC822IDBackfillBackendStore(t)
		source := icsSource(t, st)
		_, err := importICalendarForTest(t, st, source, cancel)
		r.NoError(err)
		result, err := importICalendarForTest(t, st, source, updated)
		r.NoError(err)
		r.Equal(1, result.Changed)
		ids := emailEvents(t, st, source)
		r.Len(ids, 1)
		row := calendarRows(t, st, ids[0])[0]
		r.Equal("cancelled", row.Event.Status)
		r.Equal("Updated", row.Subject)
		r.NotNil(row.Event.Start)
		r.Equal("2027-03-02T14:00:00Z", row.Event.Start.Format(time.RFC3339))
	})
	for _, tc := range []struct {
		name    string
		rebuild bool
	}{{"projection rebuild", true}, {"restoration", false}} {
		t.Run(tc.name, func(t *testing.T) {
			assertions, requirements := assert.New(t), require.New(t)
			st := newRFC822IDBackfillBackendStore(t)
			source := icsSource(t, st)
			for _, event := range [][]byte{initial, updated, cancel} {
				_, err := importICalendarForTest(t, st, source, event)
				requirements.NoError(err)
			}
			ids := emailEvents(t, st, source)
			requirements.Len(ids, 1)
			row := calendarRows(t, st, ids[0])[0]
			requirements.Equal("cancelled", row.Event.Status)
			if tc.rebuild {
				stored, err := st.GetMessageRaw(ids[0])
				requirements.NoError(err)
				requirements.Equal(updated, stored)
				_, err = st.db.ExecContext(t.Context(), `DELETE FROM calendar_events WHERE message_id=?`, ids[0])
				requirements.NoError(err)
				requirements.NoError(st.UpsertMessageRawWithFormat(ids[0], stored, "ics"))
				assertions.Equal(row.Event, calendarRows(t, st, ids[0])[0].Event)
			} else {
				restored := calendarDocument("REQUEST", "SEQUENCE:4\r\nDTSTART:20270302T150000Z\r\nSUMMARY:Restored\r\nORGANIZER:mailto:organizer@example.com")
				_, err := importICalendarForTest(t, st, source, restored)
				requirements.NoError(err)
				row := calendarRows(t, st, ids[0])[0]
				assertions.Equal("confirmed", row.Event.Status)
				assertions.Equal("Restored", row.Subject)
			}
		})
	}
}

func TestICalendarCancellationRetainsAttendees(t *testing.T) {
	requirements := require.New(t)
	st := newRFC822IDBackfillBackendStore(t)
	source := icsSource(t, st)
	first := calendarDocument("CANCEL", "SEQUENCE:1\r\nDTSTART:20270302T120000Z\r\nDTEND:20270302T130000Z\r\nSUMMARY:Cancelled meeting\r\nATTENDEE;PARTSTAT=ACCEPTED:mailto:guest@example.org")
	later := calendarDocument("CANCEL", "SEQUENCE:2\r\nDTSTART:20270302T120000Z\r\nDTEND:20270302T130000Z\r\nSUMMARY:Cancelled meeting")
	for _, raw := range [][]byte{first, later} {
		_, err := importICalendarForTest(t, st, source, raw)
		requirements.NoError(err)
	}
	ids := emailEvents(t, st, source)
	requirements.Len(ids, 1)
	row := calendarRows(t, st, ids[0])[0]
	requirements.Equal("Cancelled meeting", row.Subject)
	requirements.Equal("cancelled", row.Event.Status)
	requirements.NotNil(row.Event.Start)
	requirements.NotNil(row.Event.End)
	requirements.Equal("2027-03-02T12:00:00Z", row.Event.Start.Format(time.RFC3339))
	requirements.Equal("2027-03-02T13:00:00Z", row.Event.End.Format(time.RFC3339))
	requirements.Equal([]calevent.Attendee{{Email: "guest@example.org", Role: "required", RSVP: "accepted"}}, row.Event.Attendees)
	var recipient string
	requirements.NoError(st.db.QueryRowContext(t.Context(), `SELECT email_address FROM message_recipients WHERE message_id=? AND recipient_type='to'`, ids[0]).Scan(&recipient))
	requirements.Equal("guest@example.org", recipient)
	stored, err := st.GetMessageRaw(ids[0])
	requirements.NoError(err)
	requirements.Equal(first, stored)
	metadata, err := st.GetMessageMetadata(ids[0])
	requirements.NoError(err)
	var revision calevent.ICSMetadata
	requirements.NoError(json.Unmarshal([]byte(metadata.String), &revision))
	requirements.Equal(int64(2), revision.Sequence)
	requirements.Equal("cancelled", revision.Status)
}

func testICalendarCancelledDetailsStamp(t *testing.T) {
	t.Helper()
	assertions, requirements := assert.New(t), require.New(t)
	st := newRFC822IDBackfillBackendStore(t)
	source := icsSource(t, st)
	for _, fields := range []string{
		"SEQUENCE:2\r\nDTSTAMP:20270301T100000Z\r\nDTSTART:20270302T120000Z\r\nSUMMARY:Initial",
		"SEQUENCE:3\r\nSTATUS:CANCELLED",
		"SEQUENCE:2\r\nDTSTAMP:20270301T110000Z\r\nDTSTART:20270302T140000Z\r\nSUMMARY:Latest",
		"SEQUENCE:2\r\nDTSTAMP:20270301T090000Z\r\nDTSTART:20270302T100000Z\r\nSUMMARY:Older",
	} {
		raw := strings.Replace(string(calendarDocument("", fields)), "METHOD:\r\n", "", 1)
		_, err := importICalendarForTest(t, st, source, []byte(raw))
		requirements.NoError(err)
	}
	ids := emailEvents(t, st, source)
	requirements.Len(ids, 1)
	row := calendarRows(t, st, ids[0])[0]
	assertions.Equal("Initial", row.Subject)
	assertions.Equal("cancelled", row.Event.Status)
}

func TestICalendarCancellationDetails(t *testing.T) {
	const organizer = "ORGANIZER:mailto:organizer@example.com"
	const visit = "SEQUENCE:1\r\nDTSTART:20270110T120000Z\r\nSUMMARY:Westbridge inspection\r\nCOMMENT:Parking\r\nDESCRIPTION:Pay at reception\r\n" + organizer
	invite := calendarDocument("REQUEST", "DTSTAMP:20270101T120000Z\r\n"+visit)
	cancel := calendarDocument("CANCEL", "SEQUENCE:2\r\nCOMMENT:Parking\r\nCOMMENT:Refundable\r\nDESCRIPTION:Request reimbursement by Friday\r\n"+organizer)
	t.Run("matching invitation comment", func(t *testing.T) {
		st := newRFC822IDBackfillBackendStore(t)
		source := icsSource(t, st)
		for _, doc := range [][]byte{
			calendarDocument("REQUEST", "SEQUENCE:1\r\nDTSTART:20270110T120000Z\r\nCOMMENT:Reimbursement"),
			calendarDocument("CANCEL", "SEQUENCE:2\r\nCOMMENT:Reimbursement"),
		} {
			_, err := importICalendarForTest(t, st, source, doc)
			require.NoError(t, err)
		}
		_, total, err := st.SearchMessagesQueryContext(t.Context(), search.Parse("reimbursement"), 0, 10)
		require.NoError(t, err)
		assert.EqualValues(t, 1, total)
	})
	t.Run("repeated description", func(t *testing.T) {
		c, err := calevent.MergeICSCancellation(
			calendarDocument("REQUEST", "SEQUENCE:1\r\nDTSTART:20270110T120000Z\r\nDESCRIPTION:Pay"),
			calendarDocument("CANCEL", "SEQUENCE:2\r\nDESCRIPTION:Pay\r\nCOMMENT:Refund"), false, 4096)
		require.NoError(t, err)
		assert.Equal(t, "Pay\nRefund", c.Description)
	})
	for _, tc := range []struct {
		name                                 string
		email, reverse, sparse, missingStamp bool
	}{
		{"file", false, false, false, false}, {"file reversed", false, true, false, false},
		{"email", true, false, false, false}, {"email reversed", true, true, false, false},
		{"sparse", false, false, true, false}, {"email sparse", true, false, true, false}, {"email sparse first", true, true, true, false}, {"sparse first", false, true, true, false}, {"missing stamp", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := require.New(t)
			st := newRFC822IDBackfillBackendStore(t)
			docs := [][]byte{invite, cancel}
			if tc.sparse {
				docs[1] = calendarDocument("CANCEL", "SEQUENCE:2\r\n"+organizer)
			}
			if tc.missingStamp {
				docs[0] = []byte(strings.Replace(string(calendarDocument("REQUEST", visit)), "PRODID:-//Example//EN\r\n", "", 1))
			}
			if tc.reverse {
				docs[0], docs[1] = docs[1], docs[0]
			}
			var source int64
			if !tc.email {
				source = icsSource(t, st)
			}
			for i, doc := range docs {
				if tc.email {
					_, source = persistInviteEmail(t, st, fmt.Sprintf("invite-%d", i), inviteEmail(doc))
					continue
				}
				result, err := importICalendarForTest(t, st, source, doc)
				r.NoError(err)
				r.Equal(1, result.Changed)
			}
			ids := emailEvents(t, st, source)
			r.Len(ids, 1)
			row := calendarRows(t, st, ids[0])[0]
			r.Equal("cancelled", row.Event.Status)
			r.Equal("Westbridge inspection", row.Subject)
			r.NotNil(row.Event.Start)
			r.Equal("2027-01-10T12:00:00Z", row.Event.Start.Format(time.RFC3339))
			metadata, err := st.GetMessageMetadata(ids[0])
			r.NoError(err)
			var revision calevent.ICSMetadata
			r.NoError(json.Unmarshal([]byte(metadata.String), &revision))
			r.Equal(int64(2), revision.Sequence)
			r.Equal("cancelled", revision.Status)
			hits := func(query string, want int) {
				t.Helper()
				_, total, err := st.SearchMessagesQueryContext(t.Context(), search.Parse(query), 0, 10)
				r.NoError(err)
				assert.EqualValues(t, want, total)
			}
			if tc.sparse {
				from := time.Date(2027, 1, 10, 0, 0, 0, 0, time.UTC)
				page, err := st.ListCalendarOccurrencesContext(t.Context(), from, from.AddDate(0, 0, 1))
				r.NoError(err)
				r.Len(page.Occurrences, 1)
				r.Equal("cancelled", page.Occurrences[0].Status)
				hits("Westbridge", 1)
			} else {
				hits("reimbursement", 1)
				hits("Refundable", 1)
				stored, err := st.GetMessageRaw(ids[0])
				r.NoError(err)
				for _, doc := range docs {
					r.Contains(string(stored), string(doc))
				}
				r.NoError(st.withTxContext(t.Context(), func(tx *loggedTx) error { return st.refreshCalendarEventProjectionWith(t.Context(), tx, ids[0]) }))
				r.Equal(row.Event, calendarRows(t, st, ids[0])[0].Event)
				hits("reception", 1)
			}
			for _, doc := range docs {
				items, err := prepareICalendar(doc, "", tc.email)
				r.NoError(err)
				items[0].sender = "organizer@example.com"
				result, err := st.PersistICalendarContext(t.Context(), source, items)
				r.NoError(err)
				r.Equal(1, result.Unchanged)
			}
		})
	}
}

func TestICalendarCancellationFirstFill(t *testing.T) {
	invite := calendarDocument("REQUEST", "SEQUENCE:2\r\nDTSTART;VALUE=DATE:20270110")
	cancel := calendarDocument("CANCEL", "SEQUENCE:3")
	for _, tc := range []struct {
		name          string
		first, second []byte
	}{
		{"missing start", cancel, invite},
		{"same start", calendarDocument("CANCEL", "SEQUENCE:3\r\nDTSTART;VALUE=DATE:20270110"), invite},
		{"untitled invitation first", invite, cancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newRFC822IDBackfillBackendStore(t)
			source := icsSource(t, st)
			for i, doc := range [][]byte{
				tc.first, tc.second,
				calendarDocument("REQUEST", "SEQUENCE:1\r\nDTSTART;VALUE=DATE:20270110\r\nSUMMARY:Obsolete\r\nATTENDEE:mailto:obsolete@example.com"),
			} {
				result, err := importICalendarForTest(t, st, source, doc)
				require.NoError(t, err)
				if i == 2 {
					require.Equal(t, 1, result.Unchanged)
				} else {
					require.Equal(t, 1, result.Changed)
				}
			}
			ids := emailEvents(t, st, source)
			require.Len(t, ids, 1)
			row := calendarRows(t, st, ids[0])[0]
			assert.Empty(t, row.Subject)
			assert.Empty(t, row.Event.Attendees)
			assert.Equal(t, "2027-01-10", row.Event.StartDate)
		})
	}
}

func TestICalendarCancellationMIMEOnly(t *testing.T) {
	st := newRFC822IDBackfillBackendStore(t)
	const organizer = "ORGANIZER:mailto:organizer@example.com"
	doc := calendarDocument("CANCEL", "SEQUENCE:2\r\nCOMMENT:First\r\n"+organizer)
	email := strings.Replace(string(inviteEmail(doc)), "METHOD:CANCEL\r\n", "", 1)
	_, source := persistInviteEmail(t, st, "first", []byte(strings.Replace(email, "text/calendar", "text/calendar; method=CANCEL", 1)))
	persistInviteEmail(t, st, "second", inviteEmail(calendarDocument("CANCEL", "SEQUENCE:3\r\nCOMMENT:Second\r\n"+organizer)))
	persistInviteEmail(t, st, "booking", inviteEmail(calendarDocument("REQUEST", "SEQUENCE:1\r\nDTSTART:20270110T120000Z\r\nSUMMARY:Visit\r\n"+organizer)))
	ids := emailEvents(t, st, source)
	require.Len(t, ids, 1)
	row := calendarRows(t, st, ids[0])[0]
	assert.Equal(t, "Visit", row.Subject)
	assert.Equal(t, "cancelled", row.Event.Status)
	raw, err := st.GetMessageRaw(ids[0])
	require.NoError(t, err)
	assert.Contains(t, string(raw), "COMMENT:First")
	assert.Contains(t, string(raw), "COMMENT:Second")
}
