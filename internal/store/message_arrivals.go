package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// ChangeFeedWake closes on the next committed message insertion or reply link through this
// store. Subscribe before reading the position to avoid a missed commit.
func (s *Store) ChangeFeedWake() <-chan struct{} {
	d := s.db
	d.arrivalMu.Lock()
	defer d.arrivalMu.Unlock()
	if d.arrivalWake == nil {
		d.arrivalWake = make(chan struct{})
	}
	return d.arrivalWake
}

func (d *loggedDB) signalArrivals() {
	d.arrivalMu.Lock()
	defer d.arrivalMu.Unlock()
	if d.arrivalWake != nil {
		close(d.arrivalWake)
		d.arrivalWake = nil
	}
}

// MessageArrivalHead reads the committed position, including since-deleted
// arrivals. Neither backend needs a writer probe or a timestamp overlap.
func (s *Store) MessageArrivalHead(ctx context.Context) (int64, time.Time, error) {
	query := "SELECT " + s.dialect.ContentChangedNow() + ", COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'message_arrivals'), 0)"
	if s.IsPostgreSQL() {
		query = "SELECT " + s.dialect.ContentChangedNow() + ", position FROM message_arrival_clock WHERE singleton = 1"
	}
	var head int64
	var now requiredTimestamp
	err := s.db.QueryRowContext(ctx, query).Scan(&now, &head)
	return head, now.Time, err
}

// ListMessageArrivals walks one committed prefix using the ordinary feed's
// projection, sender fallback and source authorization.
func (s *Store) ListMessageArrivals(ctx context.Context, after, through, floor int64, replies bool, limit int) (ChangedMessagePage, error) {
	scope, args := sourceScopeClause(ctx, "messages.source_id")
	kind := " AND a.kind <> 1"
	if replies {
		kind = ` AND EXISTS (SELECT 1 FROM message_arrivals original WHERE original.message_id = a.message_id AND original.kind <> 1 AND original.arrival_pos > ?)
		AND (a.kind = 1 OR (a.kind <> 1 AND NOT EXISTS (SELECT 1 FROM message_arrivals linked WHERE linked.message_id = a.message_id AND linked.kind = 1)))`
	}
	query := changedMessagesColumns + `, a.arrival_pos
	FROM message_arrivals a JOIN messages ON messages.id = a.message_id
	WHERE a.arrival_pos > ? AND a.arrival_pos <= ? AND messages.deleted_at IS NULL` + kind + scope + `
	ORDER BY a.arrival_pos LIMIT ?`
	params := []any{after, through}
	if replies {
		params = append(params, floor)
	}
	params = append(params, args...)
	return s.readChangedMessages(ctx, WatermarkBounds{}, query, append(params, limit)...)
}

// ConversationSourceIDs returns only source IDs visible to this reader.
func (s *Store) ConversationSourceIDs(ctx context.Context, ids []int64) ([]int64, error) {
	predicate, args := messageExportInClause("id", ids)
	scope, scopeArgs := sourceScopeClause(ctx, "source_id")
	rows, err := s.db.QueryContext(ctx, "SELECT source_id FROM conversations WHERE "+predicate+scope, append(args, scopeArgs...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var sources []int64
	for rows.Next() {
		var source int64
		if err := rows.Scan(&source); err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

// MessageSourceID resolves a reply parent within the caller's source scope.
func (s *Store) MessageSourceID(ctx context.Context, id int64) (int64, error) {
	scope, args := sourceScopeClause(ctx, "source_id")
	var source int64
	err := s.db.QueryRowContext(ctx, "SELECT source_id FROM messages WHERE id = ?"+scope, append([]any{id}, args...)...).Scan(&source)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return source, err
}

// SenderParticipantIDs resolves an address or handle without creating identities.
func (s *Store) SenderParticipantIDs(ctx context.Context, value string) ([]int64, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM participants WHERE LOWER(email_address) = LOWER(?) OR phone_number = ? OR EXISTS (SELECT 1 FROM participant_identifiers pi WHERE pi.participant_id = participants.id AND LOWER(pi.identifier_value) = LOWER(?))`, value, value, value)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return ids, rows.Close()
}
