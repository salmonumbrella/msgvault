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
	store   *Store
	seeding bool
	uids    map[string]string // UID to reviewed hash, invalidated by any subsequent edit
}

func (s *Store) trackCardDAVUID(tx *loggedTx, uid string) {
	if tx.cardDAVChanges == nil {
		tx.cardDAVChanges = &cardDAVChanges{store: s, uids: make(map[string]string)}
	}
	tx.cardDAVChanges.uids[uid] = ""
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

// ResetRestoredCardDAVTokens runs only against an unpublished SQLite restore.
// A restored clock can reuse a sequence the device saw after the backup.
func ResetRestoredCardDAVTokens(ctx context.Context, db *sql.DB) error {
	return setRestoredCardDAVKey(ctx, db, rand.Text())
}

func setRestoredCardDAVKey(ctx context.Context, db *sql.DB, key string) error {
	if db == nil {
		return errors.New("restore database is nil")
	}
	version, err := readSchemaVersion(ctx, db, false)
	if err != nil {
		return err
	}
	if version > SchemaVersion {
		return fmt.Errorf("archive schema version %d is newer than supported version %d", version, SchemaVersion)
	}
	if version < 73 { // No People book clock before incremental sync.
		return nil
	}
	_, err = db.ExecContext(ctx, `UPDATE carddav_book_clock SET signing_key=? WHERE id=1 AND EXISTS (SELECT 1 FROM carddav_devices)`, key)
	return err
}

// Creating the clock and recording the initial members share one commit.
func (s *Store) seedCardDAVBook(ctx context.Context) error {
	// A blank key marks a restored copy. Keep ordinary restarts read-only
	// and let only the first opener replace the blank key.
	var restored bool
	err := s.db.QueryRowContext(ctx, `SELECT signing_key='' FROM carddav_book_clock WHERE id=1`).Scan(&restored)
	if err == nil && restored {
		_, err = s.db.ExecContext(ctx, `UPDATE carddav_book_clock SET signing_key=? WHERE id=1 AND signing_key=''`, rand.Text())
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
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
		if err := s.backfillInferredProfileValuesTx(ctx, tx); err != nil {
			return err
		}
		return s.visitCardDAVMembers(ctx, tx, func(uid string, _ int64) error {
			s.trackCardDAVUID(tx, uid)
			tx.cardDAVChanges.seeding = true
			return nil
		})
	})
}

// Start with the affected UIDs or journal range. Joining a derived table of
// visible people here would materialize the entire book on SQLite.
const cardDAVMemberID = `CASE WHEN ` + cardDAVApproval + ` THEN p.id ELSE 0 END`
const cardDAVCandidatesQuery = `
	WITH affected(uid) AS (VALUES %s)
	SELECT a.uid,` + cardDAVMemberID + `,COALESCE(c.body_hash,'')
	FROM affected a
	LEFT JOIN persons p ON p.vcard_uid=a.uid
	LEFT JOIN ` + cardDAVExportJoins + `
	LEFT JOIN carddav_book_changes c ON c.uid=a.uid
	WHERE ` + cardDAVApproval + ` OR c.body_hash<>''`

const cardDAVChangesQuery = `
	SELECT c.uid,c.seq,` + cardDAVMemberID + `,c.body_hash
	FROM carddav_book_changes c
	LEFT JOIN persons p ON p.vcard_uid=c.uid
	LEFT JOIN ` + cardDAVExportJoins + `
	WHERE c.seq>? AND (` + cardDAVApproval + ` OR c.seq>?) ORDER BY c.seq LIMIT ?`

// Person locks serialize writes to a UID. The transactional clock orders
// distinct UIDs by commit, so a snapshot can never skip an outstanding write.
func (c *cardDAVChanges) flush(ctx context.Context, tx *loggedTx) error {
	// A catalog edit can touch every person. Resolve visibility in batches,
	// keeping only currently or previously served members for rendering.
	type candidate struct {
		uid, previous string
		id            int64
	}
	var members []candidate
	err := queryInChunksWithValueExprContext(ctx, tx, slices.Collect(maps.Keys(c.uids)), nil, cardDAVCandidatesQuery, "(?)", func(rows *loggedRows) error {
		var m candidate
		if err := rows.Scan(&m.uid, &m.id, &m.previous); err != nil {
			return err
		}
		members = append(members, m)
		return nil
	})
	if err != nil {
		return err
	}
	slices.SortFunc(members, func(a, b candidate) int { return strings.Compare(a.uid, b.uid) })
	removed := false
	for _, member := range members {
		uid, id, previous := member.uid, member.id, member.previous
		hash := c.uids[uid]
		if id == 0 {
			hash = ""
		} else if hash == "" {
			snap, err := c.store.loadPersonVCardSnapshotTx(ctx, tx, id)
			if err != nil && !errors.Is(err, errVCardSnapshotEncoding) {
				return err
			}
			if err == nil {
				// A store-only tool must never silently leave a visible card stale.
				if cardDAVBodyHash == nil {
					return errors.New("local CardDAV renderer unavailable")
				}
				hash, err = cardDAVBodyHash(snap)
			}
			if err != nil {
				if !c.seeding {
					return err
				}
				// Phase 1 could store an unrenderable edit after approval.
				// Keep the selection pending without changing provider review
				// state. No inference revision can match a negative approval.
				if _, err := tx.ExecContext(ctx, `UPDATE carddav_exports SET approved_revision=-1 WHERE person_id=?`, id); err != nil {
					return err
				}
				continue
			}
		}
		if previous == hash {
			continue
		}
		var seq int64
		err := tx.QueryRowContext(ctx, `UPDATE carddav_book_clock SET head=head+1 WHERE id=1 RETURNING head`).Scan(&seq)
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
	err := tx.QueryRowContext(ctx, `SELECT head,removal_floor,signing_key FROM carddav_book_clock WHERE id=1 AND signing_key<>''`).Scan(&c.head, &c.floor, &c.key)
	return c, err
}

const peopleBookURN = "urn:msgvault:people:"

func (c cardDAVClock) token(position, initial int64) string {
	payload, err := binary.Append(nil, binary.BigEndian, []int64{position, initial})
	if err != nil {
		panic(err) // A pair of int64 values always has a fixed binary size.
	}
	mac := hmac.New(sha256.New, []byte(c.key))
	_, _ = mac.Write([]byte(peopleBookURN + c.device))
	_, _ = mac.Write(payload)
	return peopleBookURN + base64.RawURLEncoding.EncodeToString(mac.Sum(payload))
}

// During initial enumeration suppress removals through its starting head.
// A removal after that point can refer to a member on a delivered page.
func (c cardDAVClock) decode(token string) (int64, int64, error) {
	if token == "" {
		return 0, c.head, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, peopleBookURN))
	if err != nil || len(raw) != 16+sha256.Size {
		return 0, 0, ErrCardDAVSyncToken
	}
	var positions [2]int64
	if _, err := binary.Decode(raw, binary.BigEndian, positions[:]); err != nil {
		return 0, 0, ErrCardDAVSyncToken
	}
	position, initial := positions[0], positions[1]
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

// CardDAVExportHash resolves an explicit member (including a merge alias)
// like GET, without loading a profile just to check a DAV If condition.
// A missing or withheld card has no validator.
func (s *Store) CardDAVExportHash(ctx context.Context, uid string) (string, error) {
	var hash string
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		return s.resolveCardDAVExports(ctx, tx, []string{uid}, func(_ string, id int64) error {
			if id == 0 {
				return nil
			}
			return tx.QueryRowContext(ctx, `SELECT c.body_hash FROM persons p
				JOIN carddav_book_changes c ON c.uid=p.vcard_uid WHERE p.id=?`, id).Scan(&hash)
		})
	})
	return hash, err
}

// VisitCardDAVChanges validates the token before delivering any changes.
// An empty hash denotes a removal. Never resolve aliases for a retired UID.
// A caller requesting only ETags can use the journal without loading profiles.
func (s *Store) VisitCardDAVChanges(ctx context.Context, device, token string, limit int, loadCards bool, visit func(string, string, *PersonVCardSnapshot) error) (string, bool, error) {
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
		type change struct {
			uid, hash string
			seq, id   int64
		}
		delivered := 0
		for {
			// Close each batch before loading profiles on the same connection.
			batchSize := 256
			if limit > 0 {
				batchSize = min(batchSize, limit-delivered+1)
			}
			rows, err := tx.QueryContext(ctx, cardDAVChangesQuery, pos, initial, batchSize)
			if err != nil {
				return err
			}
			var batch []change
			for rows.Next() {
				var m change
				if err := rows.Scan(&m.uid, &m.seq, &m.id, &m.hash); err != nil {
					_ = rows.Close()
					return err
				}
				batch = append(batch, m)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for _, m := range batch {
				if err := ctx.Err(); err != nil {
					return err
				}
				if limit > 0 && delivered == limit {
					next, more = clock.token(pos, initial), true
					return nil
				}
				var snap *PersonVCardSnapshot
				if m.id == 0 {
					m.hash = ""
				} else if loadCards {
					snap, err = s.loadPersonVCardSnapshotTx(ctx, tx, m.id)
					if err != nil {
						return err
					}
				}
				if err := visit(m.uid, m.hash, snap); err != nil {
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
