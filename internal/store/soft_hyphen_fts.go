package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

func (s *Store) repairSoftHyphenFTS(ctx context.Context) error {
	if !s.FTS5Available() {
		// SQLite records a pending rebuild when FTS5 is unavailable.
		return nil
	}
	if s.IsPostgreSQL() {
		return s.repairPostgresSoftHyphenFTS(ctx)
	}

	// Preserve importer-supplied names that aren't in the stored envelope.
	const repair = `UPDATE messages_fts SET
		subject = replace(subject, char(173), ''),
		body = replace(body, char(173), ''),
		from_addr = replace(from_addr, char(173), ''),
		to_addr = replace(to_addr, char(173), ''),
		cc_addr = replace(cc_addr, char(173), '')
	WHERE rowid >= ? AND rowid < ? AND (
		instr(subject, char(173)) > 0 OR instr(body, char(173)) > 0 OR
		instr(from_addr, char(173)) > 0 OR instr(to_addr, char(173)) > 0 OR instr(cc_addr, char(173)) > 0)`
	first, last, err := s.messageIDRangeContext(ctx)
	if err != nil || last == 0 {
		return err
	}
	_, err = s.backfillFTSRangeContext(ctx, repair, first, last, nil)
	return err
}

// PostgreSQL vectors cannot recover the original text. Reindex only matches
// from stored fields so unrelated vectors remain searchable throughout.
func (s *Store) repairPostgresSoftHyphenFTS(ctx context.Context) error {
	const batchSize = 500
	env := storedFTSEnvelopeSQL("STRING_AGG")
	query := `SELECT m.id, f.matched, r.raw_data, r.compression
	FROM messages m LEFT JOIN message_bodies b ON b.message_id = m.id
	LEFT JOIN message_raw r ON r.message_id = m.id AND r.raw_format = 'beeper_json'
	CROSS JOIN LATERAL (SELECT strpos(concat(` + env.subject + ", " + env.fromAddr + ", " + env.toAddrs + ", " + env.ccAddrs + ", b.body_text, " + voiceSearchSQL(true, "m.id") + `), chr(173)) > 0 AS matched) f
	WHERE m.id > ? AND (r.message_id IS NOT NULL OR f.matched)
	ORDER BY m.id LIMIT ? FOR UPDATE OF m`
	var after int64
	for {
		var scanned int
		err := s.runMaintenance(ctx, func(ctx context.Context, tx *loggedTx) error {
			rows, err := tx.QueryContext(ctx, query, after, batchSize)
			if err != nil {
				return err
			}
			var ids []int64
			ids, after, scanned, err = scanSoftHyphenRows(rows)
			if err = errors.Join(err, rows.Close()); err != nil {
				return err
			}
			return s.reindexVoiceMessages(ctx, tx, ids)
		})
		if err != nil || scanned < batchSize {
			return err
		}
	}
}

// Advance past every candidate, even a full page of unaffected Beeper senders.
func scanSoftHyphenRows(rows *loggedRows) (ids []int64, last int64, scanned int, err error) {
	for rows.Next() {
		var matched bool
		var raw []byte
		var compression sql.NullString
		if err := rows.Scan(&last, &matched, &raw, &compression); err != nil {
			return nil, 0, 0, err
		}
		scanned++
		if matched || strings.Contains(beeperFTSSender(raw, compression, ""), "\u00ad") {
			ids = append(ids, last)
		}
	}
	return ids, last, scanned, rows.Err()
}
