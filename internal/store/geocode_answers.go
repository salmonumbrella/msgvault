package store

import (
	"context"
	"time"
)

// A GeocodeAnswer with nil coordinates records a completed search with no match.
type GeocodeAnswer struct {
	Server              string
	Latitude, Longitude *float64
	LookedUpAt          time.Time
}

func (s *Store) GeocodeAnswersContext(ctx context.Context) (map[string]GeocodeAnswer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT query, server, latitude, longitude, looked_up_at FROM geocode_answers`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	answers := make(map[string]GeocodeAnswer)
	for rows.Next() {
		var query string
		var a GeocodeAnswer
		if err := rows.Scan(&query, &a.Server, &a.Latitude, &a.Longitude, &a.LookedUpAt); err != nil {
			return nil, err
		}
		answers[query] = a
	}
	return answers, rows.Err()
}

func (s *Store) SaveGeocodeAnswerContext(ctx context.Context, query string, a GeocodeAnswer) error {
	_, err := s.db.ExecContext(ctx, s.Rebind(`INSERT INTO geocode_answers
 (query,server,latitude,longitude,looked_up_at) VALUES (?,?,?,?,?)
 ON CONFLICT (query) DO UPDATE SET server=excluded.server, latitude=excluded.latitude,
 longitude=excluded.longitude, looked_up_at=excluded.looked_up_at`), query, a.Server, a.Latitude, a.Longitude, a.LookedUpAt.UTC())
	return err
}

func (s *Store) DeleteGeocodeAnswerContext(ctx context.Context, query string) error {
	_, err := s.db.ExecContext(ctx, s.Rebind(`DELETE FROM geocode_answers WHERE query=?`), query)
	return err
}
