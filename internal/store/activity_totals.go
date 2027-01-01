package store

import (
	"cmp"
	"context"
	"slices"
	"time"

	"go.kenn.io/msgvault/internal/calrecur"
	"go.kenn.io/msgvault/internal/meetinglink"
)

type PulseActivityDay struct {
	Date    string `json:"date"`
	Email   int    `json:"email"`
	Chat    int    `json:"chat"`
	Meeting int    `json:"meeting"`
	Other   int    `json:"other"`
}

// PulseActivityContext counts each event once even when several saved people took part.
// now is in the projection's time zone. Step through civil dates independently of DST.
// Reads start a day before the grid, so a meeting there still claims its recording;
// only grid days are returned.
func (s *Store) PulseActivityContext(ctx context.Context, now time.Time) ([]PulseActivityDay, int, error) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	direct := `EXISTS (SELECT 1 FROM activity_event_persons p
			WHERE p.message_id = e.message_id AND p.evidence = 'direct')
		AND ` + FullActivityEventWhere("e")
	eligible := ` WHERE e.local_date <= ? AND e.occurred_at <= ? AND ` + direct
	ctx, release, err := s.BeginReadSnapshotContext(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer release()

	first := today.AddDate(0, 0, -83)
	from, to := first.AddDate(0, 0, -1).Format(time.DateOnly), today.Format(time.DateOnly)
	byDate := make(map[string]PulseActivityDay)
	streak := 0
	reader := s.meetingSQLReader(ctx)
	rows, err := reader.QueryContext(ctx, `SELECT e.local_date,
			SUM(CASE WHEN e.channel = 'email' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'chat' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'other' THEN 1 ELSE 0 END)
			FROM activity_events e`+eligible+`
			AND e.local_date >= ? AND e.channel <> 'meeting' GROUP BY e.local_date`, to, now.UTC(), from)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var day PulseActivityDay
		if err := rows.Scan(&day.Date, &day.Email, &day.Chat, &day.Other); err != nil {
			return nil, 0, err
		}
		byDate[day.Date] = day
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	count := func(date string) {
		day := byDate[date]
		day.Date = date
		day.Meeting++
		byDate[date] = day
	}
	counted, err := s.pulseCalendarMeetings(ctx, now, from, to, direct, count)
	if err != nil {
		return nil, 0, err
	}
	if err := s.pulseRecordings(ctx, now, from, to, eligible, counted, count); err != nil {
		return nil, 0, err
	}
	days := make([]PulseActivityDay, 0, len(byDate))
	for d := first; !d.After(today); d = d.AddDate(0, 0, 1) {
		if day, ok := byDate[d.Format(time.DateOnly)]; ok {
			days = append(days, day)
		}
	}

	// The writing streak can outlast the grid. Stop at the first missing day.
	written, err := reader.QueryContext(ctx, `SELECT DISTINCT e.local_date FROM activity_events e`+eligible+`
			AND e.direction = 'outbound' AND e.ref_kind = 'message' ORDER BY e.local_date DESC`,
		today.Format(time.DateOnly), now.UTC())
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = written.Close() }()
	want := today
	for written.Next() {
		var date string
		if err := written.Scan(&date); err != nil {
			return nil, 0, err
		}
		if streak == 0 && date != today.Format(time.DateOnly) {
			want = today.AddDate(0, 0, -1)
		}
		if date != want.Format(time.DateOnly) {
			break
		}
		streak++
		want = want.AddDate(0, 0, -1)
	}
	return days, streak, written.Err()
}

type pulseOccurrence struct {
	messageID int64
	start     time.Time
}

// Series can start before the grid and still contribute meetings to it.
func (s *Store) pulseCalendarMeetings(ctx context.Context, now time.Time, from, to, direct string, count func(string)) (map[pulseOccurrence]bool, error) {
	rows, err := s.meetingSQLReader(ctx).QueryContext(ctx, `
		SELECT c.message_id FROM calendar_events c
		JOIN activity_events e ON e.message_id = c.message_id
		WHERE e.channel = 'meeting' AND (c.kind = 'series' OR e.local_date BETWEEN ? AND ?)
		AND `+direct+` ORDER BY c.message_id`, from, to)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids, err := scanInt64Rows(rows)
	if err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil || len(ids) == 0 {
		return nil, err
	}
	start, end := personCalendarExpansionWindow(from, to, now.Location(), now)
	page, err := s.ListCalendarOccurrencesContext(ctx, start, end)
	if err != nil {
		return nil, err
	}
	counted, held := make(map[pulseOccurrence]bool), make(map[meetinglink.Key]int64)
	for _, occ := range page.Occurrences {
		if _, ok := slices.BinarySearch(ids, occ.MessageID); !ok || occ.Omitted() || (!occ.AllDay && occ.Start.After(now)) {
			continue
		}
		date, _ := calendarOccurrenceDateBounds(occ, now.Location())
		if date < from || date > to {
			continue
		}
		copied := false // held by another calendar, which has already counted it
		for _, key := range occurrenceKeys(occ) {
			held[key] = cmp.Or(held[key], occ.SourceID)
			copied = copied || held[key] != occ.SourceID
		}
		if !copied {
			count(date)
		}
		counted[pulseOccurrence{occ.MessageID, occ.Start.UTC()}] = true
	}
	return counted, nil
}

// A counted occurrence takes precedence over recordings. Otherwise the earliest
// eligible recording supplies the day for its entire linked group.
func (s *Store) pulseRecordings(ctx context.Context, now time.Time, from, to, eligible string, counted map[pulseOccurrence]bool, count func(string)) error {
	rows, err := s.meetingSQLReader(ctx).QueryContext(ctx, `
		SELECT e.message_id, e.local_date FROM activity_events e
		JOIN messages m ON m.id = e.message_id`+eligible+`
		AND e.local_date >= ? AND e.channel = 'meeting'
		AND m.message_type = 'meeting_transcript' AND m.deleted_at IS NULL
		ORDER BY e.local_date, e.message_id`, to, now.UTC(), from)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var seeds []meetinglink.Endpoint
	dates := make(map[int64]string)
	for rows.Next() {
		var id int64
		var date string
		if err := rows.Scan(&id, &date); err != nil {
			return err
		}
		seeds = append(seeds, meetinglink.Endpoint{ID: id, Kind: meetinglink.Message})
		dates[id] = date
	}
	if err := rows.Err(); err != nil || len(seeds) == 0 {
		return err
	}
	budget := len(seeds) * calrecur.SeriesReadBudget
	graph, err := s.loadMeetingDecisionGraph(ctx, seeds, &budget, false)
	if err != nil {
		return err
	}
	root, _ := graph.Reduce()
	seen := make(map[string]bool)
	for key, node := range graph.Nodes {
		if link := node.link; link != nil && link.Start != nil && counted[pulseOccurrence{link.MessageID, link.Start.UTC()}] {
			seen[root(key)] = true
		}
	}
	for _, seed := range seeds {
		key := root(seed.Reference())
		if !seen[key] {
			count(dates[seed.ID])
			seen[key] = true
		}
	}
	return nil
}
