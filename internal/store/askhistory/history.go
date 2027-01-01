// Package askhistory stores questions the owner explicitly saves after asking.
package askhistory

import (
	"context"
	"strings"
	"time"

	"go.kenn.io/kit/search/textmatch"
	"go.kenn.io/msgvault/internal/store/dbcore"
)

type Store struct{ db dbcore.Core }

func New(db dbcore.Core) *Store { return &Store{db: db} }

type AskHistoryEntry struct {
	ID          int64     `json:"id"`
	Question    string    `json:"question"`
	ResultCount int       `json:"result_count"`
	Pinned      bool      `json:"pinned"`
	RunCount    int64     `json:"run_count"`
	LastRunAt   time.Time `json:"last_run_at"`
}

const columns = "id, question, result_count, pinned, run_count, last_run_at"

func (e *AskHistoryEntry) scan(row dbcore.Scanner) error {
	return row.Scan(&e.ID, &e.Question, &e.ResultCount, &e.Pinned, &e.RunCount, &e.LastRunAt)
}

func (s *Store) List(ctx context.Context) ([]AskHistoryEntry, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM ask_history
		ORDER BY pinned DESC, last_run_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	entries := make([]AskHistoryEntry, 0)
	for rows.Next() {
		var entry AskHistoryEntry
		if err := entry.scan(rows); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *Store) Save(ctx context.Context, question string, count int, now time.Time) (AskHistoryEntry, error) {
	key := strings.Join(strings.Fields(textmatch.Fold(question)), " ")
	return s.update(ctx, `INSERT INTO ask_history (question_key, question, result_count, last_run_at)
		VALUES (?, ?, ?, ?) ON CONFLICT (question_key) DO UPDATE SET
		question = excluded.question, result_count = excluded.result_count,
		last_run_at = excluded.last_run_at, run_count = ask_history.run_count + 1`,
		key, question, count, now.UTC())
}

func (s *Store) Pin(ctx context.Context, id int64, pinned bool) (AskHistoryEntry, error) {
	return s.update(ctx, "UPDATE ask_history SET pinned = ? WHERE id = ?", pinned, id)
}

// Both saving and unpinning can put the unpinned list over its limit.
func (s *Store) update(ctx context.Context, query string, args ...any) (AskHistoryEntry, error) {
	var entry AskHistoryEntry
	err := s.db.Write(ctx, "update ask history", func(tx dbcore.Tx) error {
		if err := entry.scan(tx.QueryRowContext(ctx, query+" RETURNING "+columns, args...)); err != nil {
			return err
		}
		if entry.Pinned {
			return nil
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM ask_history WHERE NOT pinned AND id NOT IN (
			SELECT id FROM ask_history WHERE NOT pinned ORDER BY last_run_at DESC, id DESC LIMIT 500
		)`)
		return err
	})
	return entry, err
}

func (s *Store) Delete(ctx context.Context, id int64) error {
	return s.db.Write(ctx, "delete ask history entry", func(tx dbcore.Tx) error {
		return tx.QueryRowContext(ctx, "DELETE FROM ask_history WHERE id = ? RETURNING id", id).Scan(&id)
	})
}

func (s *Store) Clear(ctx context.Context) error {
	return s.db.Write(ctx, "clear ask history", func(tx dbcore.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM ask_history")
		return err
	})
}
