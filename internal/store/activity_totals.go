package store

import (
	"context"
	"time"

	"go.kenn.io/msgvault/internal/calendarwindow"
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
func (s *Store) PulseActivityContext(ctx context.Context, now time.Time) ([]PulseActivityDay, int, error) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	eligible := ` WHERE e.local_date <= ? AND e.occurred_at <= ?
		AND EXISTS (SELECT 1 FROM activity_event_persons p
			WHERE p.message_id = e.message_id AND p.evidence = 'direct')
		AND ` + FullActivityEventWhere("e")
	ctx, release, err := s.BeginReadSnapshotContext(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer release()

	grid := eligible + ` AND e.local_date >= ?`
	args := []any{today.Format(time.DateOnly), now.UTC(), today.AddDate(0, 0, -83).Format(time.DateOnly)}
	linked, err := s.pulseLinkedTranscripts(ctx, grid, args)
	if err != nil {
		return nil, 0, err
	}
	if len(linked) > 0 {
		grid += " AND e.message_id NOT IN (" + placeholders(len(linked)) + ")"
		args = append(args, linked...)
	}
	days := []PulseActivityDay{}
	streak := 0
	reader := s.meetingSQLReader(ctx)
	rows, err := reader.QueryContext(ctx, `SELECT e.local_date,
			SUM(CASE WHEN e.channel = 'email' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'chat' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'meeting' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'other' THEN 1 ELSE 0 END)
			FROM activity_events e`+grid+` GROUP BY e.local_date ORDER BY e.local_date`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var day PulseActivityDay
		if err := rows.Scan(&day.Date, &day.Email, &day.Chat, &day.Meeting, &day.Other); err != nil {
			return nil, 0, err
		}
		days = append(days, day)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	// The writing streak can outlast the grid. Stop at the first missing day.
	written, err := reader.QueryContext(ctx, `SELECT DISTINCT e.local_date FROM activity_events e`+eligible+`
			AND e.direction = 'outbound' AND e.ref_kind = 'message' ORDER BY e.local_date DESC`,
		today.Format(time.DateOnly), now.UTC())
	if err != nil {
		return nil, 0, err
	}
	defer written.Close()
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

// Only a calendar row counted in the grid can stand in for a transcript.
func (s *Store) pulseLinkedTranscripts(ctx context.Context, grid string, args []any) ([]any, error) {
	rows, err := s.meetingSQLReader(ctx).QueryContext(ctx, `
		SELECT c.message_id, c.kind, c.start_at, c.start_date, c.all_day
		FROM activity_events e JOIN calendar_events c ON c.message_id = e.message_id`+
		grid+` AND e.channel = 'meeting'`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var events []calendarwindow.CalendarOccurrence
	for rows.Next() {
		var ref meetinglink.OccurrenceRef
		var kind string
		var start nullableTimestamp
		var identity calrecur.Identity
		if err := rows.Scan(&ref.MessageID, &kind, &start, &identity.Date, &identity.AllDay); err != nil {
			return nil, err
		}
		// A series master projects its start, not every occurrence in the grid.
		if kind == calendarwindow.SeriesKind {
			identity.Instant = start.Time
			ref.Identity = identity
		}
		events = append(events, calendarwindow.CalendarOccurrence{Ref: meetinglink.FormatOccurrence(ref)})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	linked, err := s.ResolveTimelineMeetingsContext(ctx, events)
	if err != nil {
		return nil, err
	}
	var ids []any
	for _, transcripts := range linked {
		for _, id := range transcripts {
			ids = append(ids, id)
		}
	}
	return ids, nil
}
