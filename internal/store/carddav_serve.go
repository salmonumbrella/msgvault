package store

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"errors"
)

func (s *Store) IssueCardDAVDevice(ctx context.Context) (string, string, error) {
	id, password := rand.Text(), rand.Text()
	_, err := s.db.ExecContext(ctx, `INSERT INTO carddav_devices(device_id,password_digest) VALUES (?,?)`, id, CardDAVBodySHA256([]byte(password)))
	if err != nil {
		return "", "", err
	}
	return id, password, nil
}

func (s *Store) AuthenticateCardDAVDevice(ctx context.Context, id, password string) (bool, error) {
	var digest string
	err := s.db.QueryRowContext(ctx, `SELECT password_digest FROM carddav_devices WHERE device_id=?`, id).Scan(&digest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return subtle.ConstantTimeCompare([]byte(digest), []byte(CardDAVBodySHA256([]byte(password)))) == 1, nil
}

func (s *Store) CardDAVDevices(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT device_id FROM carddav_devices ORDER BY device_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) RevokeCardDAVDevice(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM carddav_devices WHERE device_id=?`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n == 0 {
		return sql.ErrNoRows
	}
	return err
}

func (s *Store) DisableCardDAVExport(ctx context.Context, id int64) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		// Write the row even though withdrawal doesn't change the projection.
		// A repeatable-read approval with a pre-withdrawal snapshot must
		// conflict at its person lock before comparing identical card bytes.
		var uid string
		err := tx.QueryRowContext(ctx, `UPDATE persons SET vcard_projection_revision=vcard_projection_revision
			WHERE id=? RETURNING vcard_uid`, id).Scan(&uid)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrPersonNotFound
		}
		if err != nil {
			return err
		}
		s.trackCardDAVUID(tx, uid)
		_, err = tx.ExecContext(ctx, `DELETE FROM carddav_exports WHERE person_id=?`, id)
		return err
	})
}

func (s *Store) PendingCardDAVExportReviews(ctx context.Context) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT e.person_id FROM carddav_exports e
		LEFT JOIN person_carddav_inference_state i ON i.person_id=e.person_id
		WHERE e.approved_revision<>COALESCE(i.inference_revision,0) ORDER BY e.person_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ReviewCardDAVExport holds the projection lock through the approval check and write.
// The caller checks the outgoing card and returns its content hash for the journal.
func (s *Store) ReviewCardDAVExport(ctx context.Context, id int64, enable bool, review func(*PersonVCardSnapshot, int64) (string, error)) error {
	check := func(tx *loggedTx) error {
		if enable {
			if err := s.lockCardDAVReviewPersonTx(ctx, tx, id, ""); err != nil {
				return err
			}
		}
		snap, err := s.loadPersonVCardSnapshotTx(ctx, tx, id)
		if err != nil {
			return err
		}
		state, err := s.getCardDAVInferenceExportStateTx(ctx, tx, id)
		if err != nil {
			return err
		}
		hash, err := review(snap, state.InferenceRevision)
		if err != nil || !enable {
			return err
		}
		uid := snap.Profile.Person.VCardUID
		s.trackCardDAVUID(tx, uid)
		tx.cardDAVChanges.uids[uid] = hash
		_, err = tx.ExecContext(ctx, `INSERT INTO carddav_exports(person_id,approved_revision) VALUES (?,?)
			ON CONFLICT(person_id) DO UPDATE SET approved_revision=excluded.approved_revision`, id, state.InferenceRevision)
		return err
	}
	if !enable {
		return s.withReadSnapshotContext(ctx, check)
	}
	_, err := retryWriteWhen(ctx, "approve CardDAV export", func() (*struct{}, error) {
		err := s.withTxOptionsContext(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, check)
		if errors.Is(err, errCardDAVClockConflict) {
			return nil, err
		}
		if s.dialect.IsSerializationFailureError(err) || errors.Is(err, ErrVCardProjectionConflict) {
			return nil, ErrCardDAVReviewStale
		}
		return nil, err
	}, func(err error) bool { return errors.Is(err, errCardDAVClockConflict) })
	return err
}

const cardDAVApproval = `e.approved_revision=COALESCE(i.inference_revision,0)`
const cardDAVExportJoins = `carddav_exports e ON e.person_id=p.id
			LEFT JOIN person_carddav_inference_state i ON i.person_id=p.id`
const visibleCardDAVExports = ` FROM persons p JOIN ` + cardDAVExportJoins + ` WHERE ` + cardDAVApproval

// Buffer canonical members so snapshot reads can reuse the transaction after
// the membership cursor closes.
func (s *Store) visitCardDAVMembers(ctx context.Context, db contextRowsQuerier, visit func(string, int64) error) error {
	rows, err := db.QueryContext(ctx, "SELECT p.id,p.vcard_uid"+visibleCardDAVExports+" ORDER BY p.vcard_uid"+s.bytewiseTextCollation())
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	type member struct {
		id  int64
		uid string
	}
	var members []member
	for rows.Next() {
		var m member
		if err := rows.Scan(&m.id, &m.uid); err != nil {
			return err
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, m := range members {
		if err := visit(m.uid, m.id); err != nil {
			return err
		}
	}
	return nil
}

// VisitCardDAVExportUIDs resolves visible members without loading profiles.
func (s *Store) VisitCardDAVExportUIDs(ctx context.Context, uids []string, visit func(string, bool) error) error {
	return s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		return s.resolveCardDAVExports(ctx, tx, uids, func(uid string, id int64) error {
			return visit(uid, id != 0)
		})
	})
}

// VisitCardDAVExports reads one consistent book. A nil list enumerates canonical
// cards. Explicit lookups preserve order and report missing members with nil.
func (s *Store) VisitCardDAVExports(ctx context.Context, uids []string, visit func(string, *PersonVCardSnapshot) error) error {
	return s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		return s.resolveCardDAVExports(ctx, tx, uids, func(uid string, id int64) error {
			if id == 0 {
				return visit(uid, nil)
			}
			snap, err := s.loadPersonVCardSnapshotTx(ctx, tx, id)
			if err != nil {
				return err
			}
			return visit(uid, snap)
		})
	})
}

func (s *Store) resolveCardDAVExports(ctx context.Context, tx *loggedTx, uids []string, visit func(string, int64) error) error {
	if uids == nil {
		return s.visitCardDAVMembers(ctx, tx, visit)
	}
	for _, uid := range uids {
		var id int64
		err := tx.QueryRowContext(ctx, "SELECT p.id"+visibleCardDAVExports+" AND p.vcard_uid=?", uid).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			alias, e := s.getPersonUIDAliasTx(ctx, tx, uid)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if alias != nil && alias.SurvivingPersonID != nil {
				err = tx.QueryRowContext(ctx, "SELECT p.id"+visibleCardDAVExports+" AND p.id=?", *alias.SurvivingPersonID).Scan(&id)
			}
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err := visit(uid, id); err != nil {
			return err
		}
	}
	return nil
}
