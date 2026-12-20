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
	defer rows.Close()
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
	_, err := s.db.ExecContext(ctx, `DELETE FROM carddav_devices WHERE device_id=?`, id)
	return err
}

func (s *Store) DisableCardDAVExport(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM carddav_exports WHERE person_id=?`, id)
	return err
}

// ReviewCardDAVExport holds the projection lock through the approval check and write.
// The caller renders and compares the exact outgoing card inside review.
func (s *Store) ReviewCardDAVExport(ctx context.Context, id int64, enable bool, review func(*PersonVCardSnapshot, int64) error) error {
	check := func(tx *loggedTx) error {
		if enable {
			if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
				return err
			}
			if s.cardDAVReviewPersonLockHook != nil {
				s.cardDAVReviewPersonLockHook()
			}
			if err := s.lockPersonVCardProjectionTx(ctx, tx, id, ""); err != nil {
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
		if err := review(snap, state.InferenceRevision); err != nil || !enable {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO carddav_exports(person_id,approved_revision) VALUES (?,?)
			ON CONFLICT(person_id) DO UPDATE SET approved_revision=excluded.approved_revision`, id, state.InferenceRevision)
		return err
	}
	if !enable {
		return s.withReadSnapshotContext(ctx, check)
	}
	err := s.withTxOptionsContext(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead}, check)
	if s.dialect.IsSerializationFailureError(err) || errors.Is(err, ErrVCardProjectionConflict) {
		return ErrCardDAVReviewStale
	}
	return err
}

// VisitCardDAVExports reads one consistent book. A nil list enumerates canonical
// cards. Explicit lookups preserve order and report missing members with nil.
func (s *Store) VisitCardDAVExports(ctx context.Context, uids []string, visit func(string, *PersonVCardSnapshot) error) error {
	return s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		const visible = ` FROM persons p JOIN carddav_exports e ON e.person_id=p.id
			LEFT JOIN person_carddav_inference_state i ON i.person_id=p.id
			WHERE e.approved_revision=COALESCE(i.inference_revision,0)`
		if uids == nil {
			rows, err := tx.QueryContext(ctx, "SELECT p.vcard_uid"+visible+" ORDER BY p.vcard_uid")
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var uid string
				if err := rows.Scan(&uid); err != nil {
					return err
				}
				uids = append(uids, uid)
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		for _, uid := range uids {
			var id int64
			err := tx.QueryRowContext(ctx, "SELECT p.id"+visible+" AND p.vcard_uid=?", uid).Scan(&id)
			if errors.Is(err, sql.ErrNoRows) {
				alias, e := s.getPersonUIDAliasTx(ctx, tx, uid)
				if e != nil && !errors.Is(e, sql.ErrNoRows) {
					return e
				}
				if alias != nil && alias.SurvivingPersonID != nil {
					err = tx.QueryRowContext(ctx, "SELECT p.id"+visible+" AND p.id=?", *alias.SurvivingPersonID).Scan(&id)
				}
			}
			if errors.Is(err, sql.ErrNoRows) {
				if err := visit(uid, nil); err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			snap, err := s.loadPersonVCardSnapshotTx(ctx, tx, id)
			if err != nil {
				return err
			}
			if err := visit(uid, snap); err != nil {
				return err
			}
		}
		return nil
	})
}
