package notedates

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type dateCase struct{ text, want, title string }

func TestFind(t *testing.T) {
	tuesday := time.Date(2026, 10, 13, 9, 0, 0, 0, time.UTC)
	checkDates(t, tuesday, []dateCase{
		{"Send the pilot numbers next Tuesday", "2026-10-20", "Send the pilot numbers"},
		{"Call about the offer on Friday", "2026-10-16", "Call about the offer"},
		{"Did not reply, call Friday", "2026-10-16", "Did not reply, call"},
		{"Not free this week, call Tuesday", "2026-10-20", "Not free this week, call"},
		{"Call Alex, tomorrow, about rent", "2026-10-14", "Call Alex, about rent"},
		{"Call Alex Friday 3pm", "2026-10-16", "Call Alex 3pm"},
		{"Call Friday 10:30", "2026-10-16", "Call 10:30"},
		{"Call tomorrow after lunch", "2026-10-14", "Call after lunch"},
		{"Call Friday before noon", "2026-10-16", "Call before noon"},
		{"Lunch this Friday", "2026-10-16", "Lunch"},
		{"Check in tomorrow", "2026-10-14", "Check in"},
		{"Check in on Friday", "2026-10-16", "Check in"},
		{"Send it to Alex on Friday at noon", "2026-10-16", "Send it to Alex at noon"},
		{"tomorrow and Friday", "2026-10-14", "And Friday"},
		{"next fri", "2026-10-23", "Follow up"},
		{"tomorrow", "2026-10-14", "Follow up"},
		{"in 2 weeks check in", "2026-10-27", "Check in"},
		{"in a month", "2026-11-13", "Follow up"},
		{"next week", "2026-10-19", "Follow up"},
		{"renew the lease next month", "2026-11-01", "Renew the lease"},
		{"Dec 5 dinner", "2026-12-05", "Dinner"},
		{"5 December dinner", "2026-12-05", "Dinner"},
		{"Meet on Jan 15, 2028", "2028-01-15", "Meet"},
		{"15 January 2028 dinner", "2028-01-15", "Dinner"},
		{"Send this tomorrow", "2026-10-14", "Send this"},
		{"Send this Wed or Friday", "2026-10-14", "Send or Friday"},
		{"Lunch this Sat", "2026-10-17", "Lunch"},
		{"Lunch this Sun", "2026-10-18", "Lunch"},
		{"Send the May 5 report", "2027-05-05", "Send the report"},
		{"Call Alex the day after tomorrow about rent", "2026-10-15", "Call Alex about rent"},
		{"Lunch this fri", "2026-10-16", "Lunch"},
		{"Meet on Jan 15,2028", "2028-01-15", "Meet"},
		{"Follow up on today's call next Tuesday", "2026-10-20", "Follow up on today's call"},
		{"Return the sun hat on Thursday", "2026-10-15", "Return the sun hat"},
		{"next sat", "2026-10-24", "Follow up"},
		{"wed next week", "2026-10-21", "Follow up"},
		{"Call Tuesday next week", "2026-10-20", "Call"},
		{"Send the deck the day after tomorrow", "2026-10-15", "Send the deck"},
		{"Per the 2026-10-01 call, send the deck Friday", "2026-10-16", "Per the 2026-10-01 call, send the deck"},
		{"Send the deck next Tuesday.", "2026-10-20", "Send the deck"},
		{"Tomorrow, call Alex", "2026-10-14", "Call Alex"},
		{"Dinner Dec 5th", "2026-12-05", "Dinner"},
		{"Jan 3", "2027-01-03", "Follow up"},
		{"Oct 13", "2026-10-13", "Follow up"},
		{"by 2026-11-02 send it", "2026-11-02", "Send it"},
	})

	friday := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	checkDates(t, friday, []dateCase{
		{"Lunch on Jan. 15", "2027-01-15", "Lunch"},
		{"Dinner Friday, Dec. 11", "2027-12-11", "Dinner"},
		{"Dinner Friday - Dec 11", "2027-12-11", "Dinner"},
		{"Dinner Fri., Dec 11", "2027-12-11", "Dinner"},
		{"Dinner Friday, December 11", "2027-12-11", "Dinner"},
		{"Dinner on Friday 11 December", "2027-12-11", "Dinner"},
		{"Dinner next Friday, Dec 11", "2027-12-11", "Dinner"},
		{"Dinner Friday, December 11th", "2027-12-11", "Dinner"},
		{"Lunch Friday, Sept 10", "2027-09-10", "Lunch"},
		{"Lunch Sat, Dec 11", "2027-12-11", "Lunch"},
		{"Send it Tue 2027-01-26", "2027-01-26", "Send it"},
		{"Call Tues next week", "2027-01-05", "Call"},
		{"Call Thurs", "2027-01-07", "Call"},
		{"Lunch Dec 5th, then call Friday", "2027-12-05", "Lunch, then call Friday"},
		{"Send Feb 30, 2027-02-03", "2027-02-03", "Send Feb 30"},
		{"Call Thur", "2027-01-07", "Call"},
		{"Lunch this Wed, 3rd Feb", "2027-02-03", "Lunch"},
	})

	zone := time.FixedZone("UTC+14", 14*3600)
	// 2026-10-13 12:00 UTC is already 2026-10-14 in UTC+14.
	checkDates(t, time.Date(2026, 10, 13, 12, 0, 0, 0, time.UTC).In(zone), []dateCase{
		{"tomorrow", "2026-10-15", "Follow up"},
	})

	text := "Café in 1 month"
	m, ok := Find(text, time.Date(2024, 1, 31, 0, 0, 0, 0, time.UTC))
	require.True(t, ok)
	assert.Equal(t, "2024-02-29", m.Date)
	assert.Equal(t, "in 1 month", text[m.Start:m.End])
}

func checkDates(t *testing.T, today time.Time, cases []dateCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.text, func(t *testing.T) {
			m, ok := Find(tc.text, today)
			require.True(t, ok)
			assert.Equal(t, tc.want, m.Date)
			assert.Equal(t, tc.title, ReminderTitle(tc.text, m))
		})
	}
}

func TestFindRejects(t *testing.T) {
	today := time.Date(2026, 10, 13, 0, 0, 0, 0, time.UTC)
	for _, text := range []string{
		"Call a week from Friday", "Call two weeks after Friday", "Call before Friday",
		"Call a week on Friday", "Call two weeks on Friday", "Call Friday week",
		"Call Friday fortnight", "Call a fortnight on Friday", "Send the weekly Friday update",
		"Call every Friday", "Not Friday, call Tuesday", "We met last Friday",
		"Do not call Friday, call Tuesday", "Don't call Alex Friday", "Don’t call Alex Friday", "Never call Friday",
		"Upgrade to 1.5 may break, check tomorrow",
		"Meet Jan 15 2030 hr", "Meet Jan 15 2030 hrs", "Meet Jan 15 2030 hours",
		"Call Tuesday of next week", "Call next week Tuesday", "Call after the first Friday",
		"Call tomorrow before Friday", "Call until the next Tuesday",
		"Dinner Friday 12/11", "Dinner Friday 12.11", "Dinner Friday 12-11", "Dinner Friday 11th",
		"Dinner Friday (Dec 11)", "Dinner Friday the 11th", "Dinner Fri. Dec 11",
		"Dinner Friday – Dec 11", "Dinner Friday — Dec 11", "Conference Dec 11-12",
		"Send May 5 2027-01-01", "Send May 5, 2027-01-01 then Friday",
		"Call Friday. Dec 11 is the deadline",
		"in 2 weeks' time", "Friday, Feb 30", "Meet Friday, May 5 2023", "Call 'Friday'",
		"Meet Feb 29 2024", "Meet 15 Jan, 2025",
		"today’s call", "sat", "sun", "wed",
		"no date here", "Feb 30", "Feb 30, 2028", "29 February 2027",
		"in 0 days", "in 400 days", "mondays", "2026-13-01",
	} {
		_, ok := Find(text, today)
		assert.False(t, ok, text)
	}
}
