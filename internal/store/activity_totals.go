package store

import (
	"context"
	"time"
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
	eligible := ` FROM activity_events e
		WHERE e.local_date <= ? AND e.occurred_at <= ?
		AND EXISTS (SELECT 1 FROM activity_event_persons p
			WHERE p.message_id = e.message_id AND p.evidence = 'direct')
		AND ` + FullActivityEventWhere("e")
	days := []PulseActivityDay{}
	streak := 0
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		rows, err := tx.QueryContext(ctx, `SELECT e.local_date,
			SUM(CASE WHEN e.channel = 'email' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'chat' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'meeting' THEN 1 ELSE 0 END),
			SUM(CASE WHEN e.channel = 'other' THEN 1 ELSE 0 END)`+eligible+`
			AND e.local_date >= ? GROUP BY e.local_date ORDER BY e.local_date`,
			today.Format(time.DateOnly), now.UTC(), today.AddDate(0, 0, -83).Format(time.DateOnly))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var day PulseActivityDay
			if err := rows.Scan(&day.Date, &day.Email, &day.Chat, &day.Meeting, &day.Other); err != nil {
				return err
			}
			days = append(days, day)
		}
		if err := rows.Err(); err != nil {
			return err
		}

		// The writing streak can outlast the grid. Stop at the first missing day.
		written, err := tx.QueryContext(ctx, `SELECT DISTINCT e.local_date`+eligible+`
			AND e.direction = 'outbound' AND e.ref_kind = 'message' ORDER BY e.local_date DESC`,
			today.Format(time.DateOnly), now.UTC())
		if err != nil {
			return err
		}
		defer written.Close()
		want := today
		for written.Next() {
			var date string
			if err := written.Scan(&date); err != nil {
				return err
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
		return written.Err()
	})
	return days, streak, err
}
