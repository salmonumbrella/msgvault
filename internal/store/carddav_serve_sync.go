package store

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

var (
	ErrCardDAVSyncToken     = errors.New("invalid CardDAV sync token")
	errCardDAVClockConflict = errors.New("CardDAV book changed during review")
	cardDAVBodyHash         func(*PersonVCardSnapshot) (string, error)
)

// RegisterCardDAVBodyHash lets the DAV package supply the exact GET renderer
// at initialization without making the store depend on the protocol package.
func RegisterCardDAVBodyHash(render func(*PersonVCardSnapshot) (string, error)) {
	cardDAVBodyHash = render
}

type cardDAVChanges struct {
	store *Store
	uids  map[string]struct{}
}

func (s *Store) trackCardDAVUID(tx *loggedTx, uid string) {
	if tx.cardDAVChanges == nil {
		tx.cardDAVChanges = &cardDAVChanges{store: s, uids: make(map[string]struct{})}
	}
	tx.cardDAVChanges.uids[uid] = struct{}{}
}

func (s *Store) updateCardDAVProjectionsTx(ctx context.Context, tx *loggedTx, stmt string, args ...any) error {
	rows, err := tx.QueryContext(ctx, stmt+" RETURNING vcard_uid", args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return err
		}
		s.trackCardDAVUID(tx, uid)
	}
	return rows.Err()
}

// Creating the clock and recording the initial members share one commit.
func (s *Store) seedCardDAVBook(ctx context.Context) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO carddav_book_clock(id,head,removal_floor,signing_key)
			VALUES (1,0,0,?) ON CONFLICT(id) DO NOTHING`, rand.Text())
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		return s.visitCardDAVMembers(ctx, tx, func(uid string, _ int64) error {
			s.trackCardDAVUID(tx, uid)
			return nil
		})
	})
}

// Person locks serialize writes to a UID. The transactional clock orders
// distinct UIDs by commit, so a snapshot can never skip an outstanding write.
func (c *cardDAVChanges) flush(ctx context.Context, tx *loggedTx) error {
	removed := false
	for _, uid := range slices.Sorted(maps.Keys(c.uids)) {
		var id int64
		var previous string
		err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT p.id`+visibleCardDAVExports+` AND p.vcard_uid=?),0),
			COALESCE((SELECT body_hash FROM carddav_book_changes WHERE uid=?),'')`, uid, uid).Scan(&id, &previous)
		if err != nil {
			return err
		}
		hash := ""
		if id != 0 {
			snap, err := c.store.loadPersonVCardSnapshotTx(ctx, tx, id)
			if err != nil {
				return err
			}
			// A store-only tool must never silently leave a visible card stale.
			if cardDAVBodyHash == nil {
				return errors.New("local CardDAV renderer unavailable")
			}
			hash, err = cardDAVBodyHash(snap)
			if err != nil {
				return err
			}
		}
		if previous == hash {
			continue
		}
		var seq int64
		err = tx.QueryRowContext(ctx, `UPDATE carddav_book_clock SET head=head+1 WHERE id=1 RETURNING head`).Scan(&seq)
		if c.store.dialect.IsSerializationFailureError(err) {
			return fmt.Errorf("%w: %w", errCardDAVClockConflict, err)
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO carddav_book_changes(uid,seq,body_hash) VALUES (?,?,?)
			ON CONFLICT(uid) DO UPDATE SET seq=excluded.seq,body_hash=excluded.body_hash`, uid, seq, hash); err != nil {
			return err
		}
		removed = removed || hash == ""
	}
	if !removed {
		return nil
	}
	return pruneCardDAVRemovals(ctx, tx, 10000)
}

func pruneCardDAVRemovals(ctx context.Context, tx *loggedTx, keep int) error {
	var floor int64
	err := tx.QueryRowContext(ctx, `SELECT seq FROM carddav_book_changes WHERE body_hash='' ORDER BY seq DESC LIMIT 1 OFFSET ?`, keep).Scan(&floor)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM carddav_book_changes WHERE body_hash='' AND seq<=?`, floor); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE carddav_book_clock SET removal_floor=? WHERE id=1`, floor)
	return err
}

type cardDAVClock struct {
	head, floor int64
	key, device string
}

func readCardDAVClock(ctx context.Context, tx *loggedTx, device string) (cardDAVClock, error) {
	c := cardDAVClock{device: device}
	err := tx.QueryRowContext(ctx, `SELECT head,removal_floor,signing_key FROM carddav_book_clock WHERE id=1`).Scan(&c.head, &c.floor, &c.key)
	return c, err
}

const syncTokenPrefix = "urn:msgvault:people:"

func (c cardDAVClock) token(position, initial int64) string {
	payload := binary.BigEndian.AppendUint64(nil, uint64(position))
	payload = binary.BigEndian.AppendUint64(payload, uint64(initial))
	mac := hmac.New(sha256.New, []byte(c.key))
	_, _ = mac.Write([]byte(syncTokenPrefix + c.device))
	_, _ = mac.Write(payload)
	return syncTokenPrefix + base64.RawURLEncoding.EncodeToString(mac.Sum(payload))
}

// During initial enumeration suppress removals through its starting head.
// A removal after that point can refer to a member on a delivered page.
func (c cardDAVClock) decode(token string) (int64, int64, error) {
	if token == "" {
		return 0, c.head, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, syncTokenPrefix))
	if err != nil || len(raw) != 16+sha256.Size {
		return 0, 0, ErrCardDAVSyncToken
	}
	position := int64(binary.BigEndian.Uint64(raw))
	initial := int64(binary.BigEndian.Uint64(raw[8:]))
	if !hmac.Equal([]byte(token), []byte(c.token(position, initial))) || position < 0 || initial < 0 || max(position, initial) > c.head || max(position, initial) < c.floor {
		return 0, 0, ErrCardDAVSyncToken
	}
	return position, initial, nil
}

func (s *Store) CardDAVSyncToken(ctx context.Context, device string) (string, error) {
	var token string
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		clock, err := readCardDAVClock(ctx, tx, device)
		if err != nil {
			return err
		}
		token = clock.token(clock.head, 0)
		return nil
	})
	return token, err
}

// VisitCardDAVChanges validates the input and precondition before delivery.
// A nil snapshot denotes a removal. Never resolve aliases for a retired UID.
func (s *Store) VisitCardDAVChanges(ctx context.Context, device, token string, limit int, check func(string) error, visit func(string, *PersonVCardSnapshot) error) (string, bool, error) {
	var next string
	var more bool
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		clock, err := readCardDAVClock(ctx, tx, device)
		if err != nil {
			return err
		}
		pos, initial, err := clock.decode(token)
		if err != nil {
			return err
		}
		next = clock.token(clock.head, 0)
		if err := check(next); err != nil {
			return err
		}
		type change struct {
			uid     string
			seq, id int64
		}
		delivered := 0
		for {
			// Close each batch before loading profiles on the same connection.
			batchSize := 256
			if limit > 0 {
				batchSize = min(batchSize, limit-delivered+1)
			}
			rows, err := tx.QueryContext(ctx, `SELECT c.uid,c.seq,COALESCE(v.id,0)
				FROM carddav_book_changes c LEFT JOIN (SELECT p.vcard_uid,p.id`+visibleCardDAVExports+`) v ON v.vcard_uid=c.uid
				WHERE c.seq>? AND (v.id IS NOT NULL OR c.seq>?) ORDER BY c.seq LIMIT ?`, pos, initial, batchSize)
			if err != nil {
				return err
			}
			var batch []change
			for rows.Next() {
				var m change
				if err := rows.Scan(&m.uid, &m.seq, &m.id); err != nil {
					_ = rows.Close()
					return err
				}
				batch = append(batch, m)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for _, m := range batch {
				if limit > 0 && delivered == limit {
					next, more = clock.token(pos, initial), true
					return nil
				}
				var snap *PersonVCardSnapshot
				if m.id != 0 {
					snap, err = s.loadPersonVCardSnapshotTx(ctx, tx, m.id)
					if err != nil {
						return err
					}
				}
				if err := visit(m.uid, snap); err != nil {
					return err
				}
				pos = m.seq
				delivered++
			}
			if len(batch) < batchSize {
				return nil
			}
		}
	})
	return next, more, err
}
