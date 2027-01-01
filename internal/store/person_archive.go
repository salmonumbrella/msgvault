package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"

	"go.kenn.io/msgvault/internal/store/dbcore"
)

type PersonArchive struct {
	PersonID   int64      `json:"person_id"`
	Archived   bool       `json:"archived"`
	ArchivedAt *time.Time `json:"archived_at"`
}

func (s *Store) GetPersonArchiveContext(ctx context.Context, personID int64) (*PersonArchive, error) {
	return readPersonArchive(ctx, s.db, personID)
}

func readPersonArchive(ctx context.Context, q dbcore.Querier, personID int64) (*PersonArchive, error) {
	state := &PersonArchive{PersonID: personID}
	err := q.QueryRowContext(ctx, `SELECT a.archived_at FROM persons p
		LEFT JOIN person_archive a ON a.person_id = p.id WHERE p.id = ?`, personID).Scan(&state.ArchivedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrPersonNotFound
	}
	if err != nil {
		return nil, err
	}
	state.Archived = state.ArchivedAt != nil
	return state, nil
}

func (s *Store) SetPersonArchiveContext(ctx context.Context, personID int64, archived bool) (*PersonArchive, error) {
	var state *PersonArchive
	err := s.mutateDirectory(ctx, func(tx *loggedTx) error {
		if _, err := s.setPeopleArchiveTx(ctx, tx, []int64{personID}, archived); err != nil {
			return err
		}
		var err error
		state, err = readPersonArchive(ctx, tx, personID)
		return err
	})
	return state, err
}

func (s *Store) SetPeopleArchiveContext(ctx context.Context, personIDs []int64, archived bool) ([]int64, error) {
	var changed []int64
	err := s.mutateDirectory(ctx, func(tx *loggedTx) error {
		var err error
		changed, err = s.setPeopleArchiveTx(ctx, tx, personIDs, archived)
		return err
	})
	return changed, err
}

func (s *Store) setPeopleArchiveTx(ctx context.Context, tx *loggedTx, personIDs []int64, archived bool) ([]int64, error) {
	if len(personIDs) == 0 {
		return nil, ErrPersonNotFound
	}
	if len(personIDs) > MaxPersonBatch {
		return nil, ErrTooManyPeople
	}
	ids := sortedUniqueInt64s(personIDs...)
	if err := s.requirePersonsExistTx(ctx, tx, ids...); err != nil {
		return nil, err
	}
	params := dbcore.Placeholders(len(ids))
	query := `DELETE FROM person_archive WHERE person_id IN (` + params + `) RETURNING person_id`
	if archived {
		query = `INSERT INTO person_archive (person_id) SELECT id FROM persons WHERE id IN (` + params + `)
			ON CONFLICT (person_id) DO NOTHING RETURNING person_id`
	}
	changed, err := dbcore.QueryIDs(ctx, tx, []int64{}, query, appendInt64Args(nil, ids)...)
	slices.Sort(changed)
	return changed, err
}
