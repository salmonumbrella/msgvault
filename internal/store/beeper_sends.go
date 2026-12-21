package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strings"
)

var ErrBeeperSendConflict = errors.New("conflicting Beeper send operation")
var ErrInvalidBeeperSend = errors.New("invalid Beeper send record")

// BeeperSend identifies one owner operation. RequestHash identifies the original
// request; PayloadHash fences unresolved copies under different operation IDs.
type BeeperSend struct {
	SourceID                 int64
	AccountID, OperationID   string
	RequestHash, PayloadHash string
}

// A receipt is replayed verbatim. Reject unknown fields so older readers
// cannot accept outcomes whose semantics they do not understand.
type beeperReceipt struct {
	Status      string `json:"status"`
	OperationID string `json:"operation_id"`
	SourceID    int64  `json:"source_id"`
	AccountID   string `json:"account_id"`
	ChatID      string `json:"chat_id"`
	PendingID   string `json:"pending_message_id"`
	ArchivedID  int64  `json:"archived_message_id"`
}

func (op BeeperSend) receipt(status, outcome string) (beeperReceipt, error) {
	var r beeperReceipt
	if op.SourceID <= 0 || strings.TrimSpace(op.AccountID) == "" || strings.TrimSpace(op.OperationID) == "" ||
		strings.TrimSpace(op.RequestHash) == "" || strings.TrimSpace(op.PayloadHash) == "" ||
		json.Unmarshal([]byte(outcome), &r, json.RejectUnknownMembers(true)) != nil || r.Status != status ||
		r.OperationID != "" && r.OperationID != op.OperationID || r.SourceID != 0 && r.SourceID != op.SourceID ||
		r.AccountID != "" && r.AccountID != op.AccountID || r.ArchivedID != 0 ||
		status == "accepted" && r.PendingID == "" ||
		r.PendingID != "" && (strings.TrimSpace(r.PendingID) == "" || strings.TrimSpace(r.ChatID) == "") {
		return r, ErrInvalidBeeperSend
	}
	switch status {
	case "remote_unknown", "accepted", "refused", "confirmed_sent", "confirmed_not_sent":
		return r, nil
	default:
		return r, ErrInvalidBeeperSend
	}
}

const beeperSendKey = "source_id = ? AND account_id = ? AND operation_id = ?"

// InspectBeeperSendContext reads owner status without pinning a message. It
// recovers the hashes needed for reconciliation even if the request was lost.
func (s *Store) InspectBeeperSendContext(ctx context.Context, op *BeeperSend) (string, error) {
	var status, outcome, chat, pending string
	stored := *op
	err := s.db.QueryRowContext(ctx, `SELECT request_hash, payload_hash, status, outcome, chat_id, pending_message_id
		FROM beeper_sends WHERE `+beeperSendKey, op.SourceID, op.AccountID, op.OperationID).
		Scan(&stored.RequestHash, &stored.PayloadHash, &status, &outcome, &chat, &pending)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	r, err := stored.receipt(status, outcome)
	if err != nil || r.ChatID != chat || r.PendingID != pending {
		return "", ErrInvalidBeeperSend
	}
	*op = stored
	return outcome, nil
}

// BeeperSendOutcomeContext replays the exact outcome for a matching request.
func (s *Store) BeeperSendOutcomeContext(ctx context.Context, op BeeperSend) (string, error) {
	request, payload := op.RequestHash, op.PayloadHash
	outcome, err := s.InspectBeeperSendContext(ctx, &op)
	if outcome != "" && (request != op.RequestHash || payload != "" && payload != op.PayloadHash) {
		return "", ErrBeeperSendConflict
	}
	return outcome, err
}

// UnresolvedBeeperSendContext locates an uncertain operation after a lost response.
func (s *Store) UnresolvedBeeperSendContext(ctx context.Context, op BeeperSend) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT operation_id FROM beeper_sends
		WHERE source_id = ? AND account_id = ? AND payload_hash = ? AND status = 'remote_unknown'`,
		op.SourceID, op.AccountID, op.PayloadHash).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func requireSendUpdate(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrBeeperSendConflict
	}
	return nil
}

// RecordBeeperSendContext inserts a claim or a known result. An already
// archived provider ID predates this receipt and cannot prove a match.
func (s *Store) RecordBeeperSendContext(ctx context.Context, op BeeperSend, status, outcome string) error {
	r, err := op.receipt(status, outcome)
	if err != nil {
		return err
	}
	if status == "confirmed_sent" || status == "confirmed_not_sent" {
		return ErrInvalidBeeperSend
	}
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		// Follow merge's lock order. Reanchor must not reassign an ID
		// between checking for an existing message and inserting the receipt.
		if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
			return err
		}
		if err := lockSourceMaintenance(ctx, tx); err != nil {
			return err
		}
		return requireSendUpdate(tx.ExecContext(ctx, `INSERT INTO beeper_sends
		(source_id, account_id, operation_id, request_hash, payload_hash, status, outcome, chat_id, pending_message_id, lookup_allowed)
		SELECT id, identifier, ?, ?, ?, ?, ?, ?, ?, NOT EXISTS (
		SELECT 1 FROM messages WHERE source_id = sources.id AND source_message_id = NULLIF(?, ''))
		FROM sources WHERE id = ? AND identifier = ? AND source_type = 'beeper'
		AND NOT EXISTS (SELECT 1 FROM source_settings WHERE source_id = sources.id AND merged_into_source_id IS NOT NULL)
		ON CONFLICT DO NOTHING`, op.OperationID, op.RequestHash, op.PayloadHash, status, outcome, r.ChatID, r.PendingID, r.PendingID, op.SourceID, op.AccountID))
	})
}

// FinishBeeperSendContext resolves only uncertain claims. Owner confirmation
// must preserve the original provider evidence, even if sync has since run.
func (s *Store) FinishBeeperSendContext(ctx context.Context, op BeeperSend, status, outcome string) error {
	r, err := op.receipt(status, outcome)
	if err != nil {
		return err
	}
	confirm := status == "confirmed_sent" || status == "confirmed_not_sent"
	return requireSendUpdate(s.db.ExecContext(ctx, `UPDATE beeper_sends
		SET status = ?, outcome = ?, chat_id = ?, pending_message_id = ?,
		lookup_allowed = lookup_allowed AND (pending_message_id <> '' OR NOT EXISTS (
		SELECT 1 FROM messages WHERE source_id = beeper_sends.source_id AND source_message_id = NULLIF(?, '')))
		WHERE `+beeperSendKey+` AND request_hash = ? AND payload_hash = ? AND status = 'remote_unknown'
		AND (chat_id = ? OR (chat_id = '' AND NOT ?))
		AND (pending_message_id = ? OR (pending_message_id = '' AND NOT ?))`,
		status, outcome, r.ChatID, r.PendingID, r.PendingID, op.SourceID, op.AccountID, op.OperationID, op.RequestHash, op.PayloadHash,
		r.ChatID, confirm, r.PendingID, confirm))
}

// The first exact outgoing match consumes lookup permission. ON DELETE SET
// NULL then leaves the receipt unlinked even if either ID is reused.
const beeperMatch = `SELECT m.id FROM messages m
		JOIN conversations c ON c.id = m.conversation_id AND c.source_id = m.source_id
		WHERE m.source_id = beeper_sends.source_id AND m.message_type = 'beeper'
		AND NOT EXISTS (SELECT 1 FROM source_merge_archive_only_messages a WHERE a.message_id = m.id)
		AND c.source_conversation_id = beeper_sends.chat_id
		AND m.source_message_id = NULLIF(beeper_sends.pending_message_id, '') AND m.source_is_from_me = TRUE`

const pinBeeperSend = `UPDATE beeper_sends SET archived_message_id = (` + beeperMatch + `), lookup_allowed = FALSE
		WHERE source_id = ? AND account_id = ? AND lookup_allowed
		AND status IN ('accepted','confirmed_sent','remote_unknown')`

// ArchivedBeeperSendContext pins a proven match on demand. A miss may
// become provable after sync, so it does not consume lookup permission.
func (s *Store) ArchivedBeeperSendContext(ctx context.Context, op BeeperSend) (int64, error) {
	var id sql.NullInt64
	err := s.db.QueryRowContext(ctx, pinBeeperSend+` AND operation_id = ? AND EXISTS (`+beeperMatch+`)
		RETURNING archived_message_id`, op.SourceID, op.AccountID, op.OperationID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = s.db.QueryRowContext(ctx, `SELECT archived_message_id FROM beeper_sends WHERE `+beeperSendKey+`
		AND status IN ('accepted','confirmed_sent','remote_unknown')`, op.SourceID, op.AccountID, op.OperationID).Scan(&id)
	}
	return id.Int64, err
}
