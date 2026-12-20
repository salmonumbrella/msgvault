package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrBeeperSendConflict = errors.New("operation ID, draft revision or unresolved Beeper send already claimed")

// BeeperSend binds a caller's immutable request to the resolved wire payload.
// The latter also fences a fresh copy of an uncertain draft under another ID.
type BeeperSend struct {
	OperationID, RequestHash, PayloadHash, DraftID string
	Revision                                       int64
}

// BeeperSendOutcomeContext returns the frozen result, even after draft retirement.
func (s *Store) BeeperSendOutcomeContext(ctx context.Context, op BeeperSend) (string, error) {
	var hash, outcome string
	err := s.db.QueryRowContext(ctx, "SELECT request_hash, outcome FROM beeper_sends WHERE operation_id = ?", op.OperationID).Scan(&hash, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err == nil && hash != op.RequestHash {
		return "", ErrBeeperSendConflict
	}
	return outcome, err
}

// RecordBeeperSendContext commits a refusal or, immediately before POST, an
// uncertain result. Only a successful insert authorizes the caller to post.
func (s *Store) RecordBeeperSendContext(ctx context.Context, op BeeperSend, status, outcome string) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO beeper_sends
		(operation_id, request_hash, payload_hash, draft_id, revision, status, outcome)
		VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		op.OperationID, op.RequestHash, op.PayloadHash, op.DraftID, op.Revision, status, outcome)
	if err != nil {
		return err
	}
	return requireSendUpdate(result)
}

func requireSendUpdate(result sql.Result) error {
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrBeeperSendConflict
	}
	return nil
}

// FinishBeeperSendContext commits the receipt and consumes only the exact
// accepted revision. A failed commit leaves the uncertain claim in force.
func (s *Store) FinishBeeperSendContext(ctx context.Context, op BeeperSend, status, outcome string) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		result, err := tx.ExecContext(ctx, `UPDATE beeper_sends SET status = ?, outcome = ?
		WHERE operation_id = ? AND request_hash = ? AND status = 'remote_unknown'`, status, outcome, op.OperationID, op.RequestHash)
		if err != nil {
			return err
		}
		if err = requireSendUpdate(result); err != nil {
			return err
		}
		if op.DraftID == "" || status != "accepted" {
			return nil
		}
		result, err = tx.ExecContext(ctx, `UPDATE beeper_drafts SET discarded_at = `+s.dialect.Now()+`, updated_at = `+s.dialect.Now()+`, revision = revision + 1
		WHERE draft_id = ? AND revision = ? AND discarded_at IS NULL AND pending_operation IS NULL`, op.DraftID, op.Revision)
		if err != nil {
			return err
		}
		return requireSendUpdate(result)
	})
}

// ArchivedBeeperSendContext requires provider evidence of authorship, never
// inferred identity or a text/time match.
func (s *Store) ArchivedBeeperSendContext(ctx context.Context, sourceID int64, chatID, pendingID string) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `SELECT m.id FROM messages m
		JOIN conversations c ON c.id = m.conversation_id AND c.source_id = m.source_id
		WHERE m.source_id = ? AND c.source_conversation_id = ?
		AND m.source_message_id = ? AND m.source_is_from_me = TRUE`, sourceID, chatID, pendingID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return id, err
}
