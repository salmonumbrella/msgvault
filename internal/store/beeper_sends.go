package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrBeeperSendConflict = errors.New("operation ID, draft revision or unresolved Beeper send already claimed")

// BeeperSend binds a caller's immutable request to the resolved archive target and content.
// The latter also fences a fresh copy of an uncertain draft under another ID.
type BeeperSend struct {
	SourceID                                       int64
	AccountID                                      string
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

// InspectBeeperSendContext recovers an operation without the original payload.
// Only the owner route may use this lookup. Both account and source must match.
func (s *Store) InspectBeeperSendContext(ctx context.Context, op *BeeperSend) (string, error) {
	var outcome string
	err := s.db.QueryRowContext(ctx, `SELECT request_hash, draft_id, revision, outcome FROM beeper_sends
		WHERE operation_id = ? AND source_id = ? AND account_id = ?`, op.OperationID, op.SourceID, op.AccountID).
		Scan(&op.RequestHash, &op.DraftID, &op.Revision, &outcome)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return outcome, err
}

// UnresolvedBeeperSendContext recovers an uncertain operation key after the
// owner's response was lost. The partial unique index still gates the POST.
func (s *Store) UnresolvedBeeperSendContext(ctx context.Context, op BeeperSend) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT operation_id FROM beeper_sends
        WHERE source_id = ? AND account_id = ? AND payload_hash = ?
        AND status = 'remote_unknown'`, op.SourceID, op.AccountID, op.PayloadHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// RecordBeeperSendContext commits a refusal or, immediately before POST, an
// uncertain result. Only a successful insert authorizes the caller to post.
func (s *Store) RecordBeeperSendContext(ctx context.Context, op BeeperSend, status, outcome string) error {
	result, err := s.db.ExecContext(ctx, `INSERT INTO beeper_sends
		(source_id, account_id, operation_id, request_hash, payload_hash, draft_id, revision, status, outcome)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT DO NOTHING`,
		op.SourceID, op.AccountID, op.OperationID, op.RequestHash, op.PayloadHash, op.DraftID, op.Revision, status, outcome)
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
		if op.DraftID == "" || (status != "accepted" && status != "confirmed_sent") {
			return nil
		}
		result, err = tx.ExecContext(ctx, `UPDATE beeper_drafts SET discarded_at = `+s.dialect.Now()+`, updated_at = `+s.dialect.Now()+`, revision = revision + 1
		WHERE draft_id = ? AND revision = ? AND discarded_at IS NULL AND pending_operation IS NULL`, op.DraftID, op.Revision)
		if err != nil {
			return err
		}
		// A later owner check can follow a separate edit or deletion. In
		// that case keep the newer revision and fence the old one in the ledger.
		if status == "confirmed_sent" {
			return nil
		}
		return requireSendUpdate(result)
	})
}

// ArchivedBeeperSendContext pins the first proven outgoing message under
// source ownership. Re-anchoring can change or reuse a Beeper message ID.
func (s *Store) ArchivedBeeperSendContext(ctx context.Context, op BeeperSend, chatID, pendingID string) (int64, error) {
	var pinned sql.NullInt64
	var allowed bool
	err := s.db.QueryRowContext(ctx, `SELECT archived_message_id, lookup_allowed FROM beeper_sends
		WHERE operation_id = ? AND source_id = ? AND account_id = ? AND status = 'accepted'`, op.OperationID, op.SourceID, op.AccountID).Scan(&pinned, &allowed)
	if err != nil || pinned.Valid || !allowed || pendingID == "" {
		return pinned.Int64, err
	}
	var id int64
	err = s.db.QueryRowContext(ctx, `SELECT m.id FROM messages m
		JOIN conversations c ON c.id = m.conversation_id AND c.source_id = m.source_id
		WHERE m.source_id = ? AND c.source_conversation_id = ?
		AND m.source_message_id = ? AND m.source_is_from_me = TRUE`, op.SourceID, chatID, pendingID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	result, err := s.db.ExecContext(ctx, `UPDATE beeper_sends SET archived_message_id = ?
		WHERE operation_id = ? AND archived_message_id IS NULL AND lookup_allowed`, id, op.OperationID)
	if err != nil {
		return 0, err
	}
	if err = requireSendUpdate(result); err != nil {
		return 0, err
	}
	return id, nil
}
