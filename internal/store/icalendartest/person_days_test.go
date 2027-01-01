package icalendartest

import (
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/importer"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/timeline"
)

const people = "ORGANIZER;CN=Owner:mailto:owner@example.test\r\nATTENDEE;CN=Owner;PARTSTAT=ACCEPTED:mailto:owner@example.test\r\nATTENDEE;CN=Ada Example;PARTSTAT=ACCEPTED:mailto:ada@example.test\r\n"

func event(lines string) string {
	return "BEGIN:VEVENT\r\nUID:weekly@example.test\r\nDTSTAMP:20240201T000000Z\r\nSUMMARY:Check-in\r\n" + lines + people + "END:VEVENT\r\n"
}

func TestPersonDaysRepeatingMeeting(t *testing.T) {
	series := "DTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\nRRULE:FREQ=WEEKLY;COUNT=3\r\n"
	for _, tc := range []struct {
		name, ics string
		want      []string
	}{
		{"control: single meeting", event("DTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\n"), []string{"2024-03-05"}},
		{"later dates", event(series), []string{"2024-03-19", "2024-03-12", "2024-03-05"}},
		{"first date cancelled", event(series) + event("RECURRENCE-ID:20240305T160000Z\r\nDTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\nSTATUS:CANCELLED\r\n"), []string{"2024-03-19", "2024-03-12"}},
		{"first date moved", event(series) + event("RECURRENCE-ID:20240305T160000Z\r\nDTSTART:20240307T160000Z\r\nDTEND:20240307T163000Z\r\n"), []string{"2024-03-19", "2024-03-12", "2024-03-07"}},
		{"first date removed by EXDATE", event(series + "EXDATE:20240305T160000Z\r\n"), []string{"2024-03-19", "2024-03-12"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, id := projectPersonMeetings(t, tc.ics, "UTC")
			cfg := config.NewDefaultConfig()
			cfg.Data.DataDir = t.TempDir()
			src, err := timeline.NewStoreSources(st, cfg)
			require.NoError(t, err)
			src.Clock = func() time.Time { return time.Date(2024, 4, 15, 12, 0, 0, 0, time.UTC) }
			view, err := timeline.Build(ctx, src, timeline.Request{With: "person:" + strconv.FormatInt(id, 10), From: "2024-03-01", To: "2024-03-31", Scope: timeline.Scope{Owner: true}})
			require.NoError(t, err)
			shown := []string{}
			for _, e := range view.History {
				shown = append(shown, timeline.EntryLocalDate(e, time.UTC))
			}
			assert.Equal(t, tc.want, shown, "timeline")

			page, err := st.PersonDaysContext(ctx, store.PersonDaysRequest{PersonID: id})
			require.NoError(t, err)
			listed := []string{}
			for _, d := range page.Days {
				listed = append(listed, d.LocalDate)
				day, err := st.PersonDayContext(ctx, store.PersonDayRequest{PersonID: id, LocalDate: d.LocalDate})
				require.NoError(t, err)
				assert.Equal(t, d.EventCount, day.ActivityTotalCount)
				require.Len(t, day.Activity, 1)
				assert.Equal(t, d.LocalDate, day.Activity[0].OccurredAt.Format(time.DateOnly))
			}
			assert.Equal(t, tc.want, listed, "person days")
			if tc.name == "first date cancelled" {
				day, err := st.PersonDayContext(ctx, store.PersonDayRequest{PersonID: id, LocalDate: "2024-03-05"})
				require.NoError(t, err)
				assert.Empty(t, day.Activity)
			}
		})
	}
}

func projectPersonMeetings(t *testing.T, ics, zone string, hours ...int) (*store.Store, int64) {
	t.Helper()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	path := filepath.Join(t.TempDir(), "calendar.ics")
	require.NoError(t, os.WriteFile(path, []byte("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//demo//EN\r\n"+ics+"END:VCALENDAR\r\n"), 0o600))
	_, err := importer.ImportICS(ctx, slog.New(slog.DiscardHandler), st, path, "demo-calendar")
	require.NoError(t, err)
	var participant int64
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT id FROM participants WHERE email_address = 'ada@example.test'`).Scan(&participant))
	person, _, err := st.CreatePersonFromParticipant(participant)
	require.NoError(t, err)
	if len(hours) > 0 {
		f := storetest.NewOn(t, st)
		owner := f.EnsureParticipant("owner@example.test", "Owner", "example.test")
		for _, h := range hours {
			id := f.NewMessage().WithSourceMessageID(strconv.Itoa(h)).WithSentAt(time.Date(2024, 3, 12, h, 0, 0, 0, time.UTC)).Create(t, st)
			require.NoError(t, st.ReplaceMessageRecipients(id, "from", []int64{participant}, []string{"Ada"}))
			require.NoError(t, st.ReplaceMessageRecipients(id, "to", []int64{owner}, []string{"Owner"}))
		}
	}
	projector, err := activity.NewProjector(activityrepo.New(st), activity.Options{Timezone: zone})
	require.NoError(t, err)
	_, err = projector.RunOnce(ctx)
	require.NoError(t, err)

	return st, person.ID
}

func TestPersonDaysMeetingPages(t *testing.T) {
	st, id := projectPersonMeetings(t, event("DTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\nRRULE:FREQ=WEEKLY;COUNT=3\r\n"), "UTC", 12)
	req := store.PersonDaysRequest{PersonID: id, From: "2024-03-12", To: "2024-03-19", Limit: 1, Offset: 1}
	page, err := st.PersonDaysContext(t.Context(), req)
	require.NoError(t, err)
	assert.Equal(t, int64(2), page.TotalCount)
	require.Len(t, page.Days, 1)
	assert.Equal(t, "2024-03-12", page.Days[0].LocalDate)
	assert.Equal(t, int64(2), page.Days[0].EventCount)
	req.Offset = 3
	page, err = st.PersonDaysContext(t.Context(), req)
	require.NoError(t, err)
	assert.Empty(t, page.Days)
	assert.Equal(t, int64(2), page.TotalCount)
	day, err := st.PersonDayContext(t.Context(), store.PersonDayRequest{PersonID: id, LocalDate: "2024-03-12", Limit: 1})
	require.NoError(t, err)
	assert.Equal(t, int64(2), day.ActivityTotalCount)
	require.Len(t, day.Activity, 1)
	assert.Equal(t, 16, day.Activity[0].OccurredAt.Hour())

	a := event("DTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\nRRULE:FREQ=WEEKLY;COUNT=3\r\n")
	b := strings.NewReplacer("weekly@", "two@", "T16", "T10").Replace(a)
	st, id = projectPersonMeetings(t, a+b, "UTC", 8, 9, 12, 14, 18, 20)
	get := func(limit, offset int) *store.PersonDayPage {
		d, err := st.PersonDayContext(t.Context(), store.PersonDayRequest{PersonID: id, LocalDate: "2024-03-12", Limit: limit, Offset: offset})
		require.NoError(t, err)
		require.Equal(t, int64(8), d.ActivityTotalCount)
		return d
	}
	var hours []int
	all := get(100, 0).Activity
	for _, r := range all {
		hours = append(hours, r.OccurredAt.Hour())
	}
	require.Equal(t, []int{20, 18, 16, 14, 12, 10, 9, 8}, hours)
	for limit := 1; limit <= 9; limit++ {
		for offset := range 11 {
			lo := min(offset, 8)
			require.Equal(t, all[lo:min(lo+limit, 8)], get(limit, offset).Activity, "limit %d offset %d", limit, offset)
		}
	}
	require.Empty(t, get(5, math.MaxInt).Activity)
}

func TestPersonDaysMeetingDates(t *testing.T) {
	const start = "DTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\n"
	const weekly = "RRULE:FREQ=WEEKLY\r\n"
	const hourly = "RRULE:FREQ=HOURLY;COUNT=3\r\n"
	const cancel = "RECURRENCE-ID:20240305T160000Z\r\n" + start + "STATUS:CANCELLED\r\n"
	other := strings.Replace(event(start+"RRULE:FREQ=WEEKLY;COUNT=2\r\n"), "weekly@", "other@", 1)
	now := time.Date(2024, 3, 26, 16, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, ics string
		want      []string
	}{
		{"local across DST", event("DTSTART:20240305T010000Z\r\nDTEND:20240305T013000Z\r\nRRULE:FREQ=WEEKLY;COUNT=2\r\n"), []string{"2024-03-11", "2024-03-04"}},
		{"all day", event("DTSTART;VALUE=DATE:20240305\r\nDTEND;VALUE=DATE:20240306\r\nRRULE:FREQ=WEEKLY;COUNT=2\r\n"), []string{"2024-03-12", "2024-03-05"}},
		{"no end", event(start + weekly), []string{"2024-03-26", "2024-03-19", "2024-03-12", "2024-03-05"}},
		{"long finite", event(start + "RRULE:FREQ=WEEKLY;COUNT=520\r\n"), []string{"2024-03-26", "2024-03-19", "2024-03-12", "2024-03-05"}},
		{"future", event(strings.ReplaceAll(start, "20240305", "20240525") + weekly), []string{"2024-05-25"}},
		{"finite", event(strings.ReplaceAll(start, "20240305", "20240525") + "RRULE:FREQ=WEEKLY;COUNT=2\r\n"), []string{"2024-05-25"}},
		{"edited into the future", event(start+"RRULE:FREQ=WEEKLY;COUNT=3\r\n") + event("RECURRENCE-ID:20240312T160000Z\r\nDTSTART:20240409T160000Z\r\nDTEND:20240409T163000Z\r\n"), []string{"2024-03-19", "2024-03-05"}},
		{"future all day in Berlin", "BEGIN:VTIMEZONE\r\nTZID:Europe/Berlin\r\nBEGIN:STANDARD\r\nDTSTART:19701025T030000\r\nTZOFFSETFROM:+0200\r\nTZOFFSETTO:+0100\r\nEND:STANDARD\r\nEND:VTIMEZONE\r\nX-WR-TIMEZONE:Europe/Berlin\r\n" + event("DTSTART;VALUE=DATE:20240501\r\nDTEND;VALUE=DATE:20240502\r\nRRULE:FREQ=DAILY\r\n"), []string{"2024-05-01"}},
		{"future across DST", event("DTSTART;TZID=America/New_York:20250308T090000\r\nDTEND;TZID=America/New_York:20250308T093000\r\nRRULE:FREQ=DAILY\r\n"), []string{"2025-03-08"}},
		{"future extra date", event(strings.ReplaceAll(start, "20240305", "20240525") + "RRULE:FREQ=WEEKLY\r\nRDATE:20240525T180000Z\r\n"), []string{"2024-05-25"}},
		{"future first cancelled", event(strings.ReplaceAll(start, "20240305", "20240525")+weekly) + event("RECURRENCE-ID:20240525T160000Z\r\n"+strings.ReplaceAll(start, "20240305", "20240525")+"STATUS:CANCELLED\r\n"), []string{}},
		{"unsupported", event(strings.ReplaceAll(start, "20240305", "20240306")+hourly) + other, []string{"2024-03-12", "2024-03-05"}},
		{"unsupported cancelled", event(start+hourly) + event(cancel), []string{}},
		{"work limit", event(strings.ReplaceAll(start, "20240305", "18000305")+"RRULE:FREQ=DAILY\r\nEXDATE:18000305T160000Z\r\n") + other, []string{"2024-03-12", "2024-03-05"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, id := projectPersonMeetings(t, tc.ics, "America/New_York")
			for _, to := range []string{"", "2025-12-31"} {
				page, err := st.PersonDaysContext(t.Context(), store.PersonDaysRequest{PersonID: id, Now: now, To: to})
				require.NoError(t, err)
				dates := []string{}
				for _, d := range page.Days {
					dates = append(dates, d.LocalDate)
					assert.Equal(t, int64(1), d.EventCount)
				}
				assert.Equal(t, tc.want, dates)
				assert.Equal(t, int64(len(tc.want)), page.TotalCount)
			}
		})
	}
}

func TestPersonDaysMissingCancellation(t *testing.T) {
	const start = "DTSTART:20240305T160000Z\r\nDTEND:20240305T163000Z\r\n"
	series := event(start + "RRULE:FREQ=WEEKLY;COUNT=2\r\n")
	cancel := event("RECURRENCE-ID:20240305T160000Z\r\n" + start + "STATUS:CANCELLED\r\n")
	other := strings.NewReplacer("weekly@", "other@", "20240305", "20240306").Replace(series)
	st, id := projectPersonMeetings(t, series+cancel+other, "UTC")
	ctx := t.Context()
	result, err := st.DB().ExecContext(ctx, "DELETE FROM message_raw WHERE message_id IN (SELECT message_id FROM calendar_events WHERE status = 'cancelled')")
	require.NoError(t, err)
	n, err := result.RowsAffected()
	require.NoError(t, err)
	require.Equal(t, int64(1), n)
	page, err := st.PersonDaysContext(ctx, store.PersonDaysRequest{PersonID: id})
	require.NoError(t, err)
	require.Len(t, page.Days, 2)
	assert.Equal(t, "2024-03-13", page.Days[0].LocalDate)
	assert.Equal(t, "2024-03-06", page.Days[1].LocalDate)
	day, err := st.PersonDayContext(ctx, store.PersonDayRequest{PersonID: id, LocalDate: "2024-03-12"})
	require.NoError(t, err)
	assert.Empty(t, day.Activity)
}
