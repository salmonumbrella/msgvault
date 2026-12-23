package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"go.kenn.io/msgvault/internal/emailtags"
)

var ErrProviderActionConflict = errors.New("action key reused for a different request")

// ProviderAction binds a receipt to its account, actor and canonical request.
type ProviderAction struct {
	emailtags.Receipt
	SourceID    int64
	Owner       string
	MessageID   int64
	RequestJSON string
	OutcomeJSON string
}

// Commit pending separately so interruption before claim remains safe to run.
func (s *Store) enqueueProviderAction(ctx context.Context, action ProviderAction) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO provider_actions (source_id,owner,action_key,kind,message_id,request_json,status,attempts,last_error,outcome_json,created_at,updated_at) VALUES (?,?,?,?,?,?,'pending',0,'','',`+s.dialect.Now()+`,`+s.dialect.Now()+`) ON CONFLICT DO NOTHING`, action.SourceID, action.Owner, action.ActionKey, action.Kind, action.MessageID, action.RequestJSON)
		return err
	})
}

func loadProviderAction(ctx context.Context, tx *loggedTx, action ProviderAction, row *ProviderAction) error {
	row.SourceID, row.Owner = action.SourceID, action.Owner
	return tx.QueryRowContext(ctx, `SELECT action_key,kind,message_id,request_json,status,attempts,last_error,outcome_json,created_at,updated_at FROM provider_actions WHERE source_id=? AND owner=? AND action_key=?`, action.SourceID, action.Owner, action.ActionKey).Scan(&row.ActionKey, &row.Kind, &row.MessageID, &row.RequestJSON, &row.Status, &row.Attempts, &row.LastError, &row.OutcomeJSON, &row.CreatedAt, &row.UpdatedAt)
}

// ReplayProviderActionContext never claims or creates actions for archive-only messages.
func (s *Store) ReplayProviderActionContext(ctx context.Context, action ProviderAction) (ProviderAction, error) {
	var row ProviderAction
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		err := loadProviderAction(ctx, tx, action, &row)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrProviderActionConflict
		}
		if err != nil {
			return err
		}
		if row.Status != emailtags.StatusApplied || !row.sameRequest(action) {
			return ErrProviderActionConflict
		}
		return nil
	})
	return row, err
}

func (row ProviderAction) sameRequest(action ProviderAction) bool {
	return row.RequestJSON == action.RequestJSON && row.Kind == action.Kind && row.MessageID == action.MessageID
}

// BeginProviderActionContext durably marks a runnable action unknown before any remote call.
// Source execution ownership must cover begin, the provider call and finish.
func (s *Store) BeginProviderActionContext(ctx context.Context, action ProviderAction) (ProviderAction, bool, error) {
	if err := s.enqueueProviderAction(ctx, action); err != nil {
		return ProviderAction{}, false, err
	}
	var row ProviderAction
	claimed := false
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := loadProviderAction(ctx, tx, action, &row); err != nil {
			return err
		}
		if !row.sameRequest(action) {
			return ErrProviderActionConflict
		}
		result, err := tx.ExecContext(ctx, `UPDATE provider_actions SET status='unknown',attempts=attempts+1,last_error='',updated_at=`+s.dialect.Now()+` WHERE source_id=? AND owner=? AND action_key=? AND status IN ('pending','failed')`, action.SourceID, action.Owner, action.ActionKey)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		claimed = n == 1
		return loadProviderAction(ctx, tx, action, &row)
	})
	return row, claimed, err
}

// FinishProviderActionContext refuses stale attempts and never rewrites an applied action.
func (s *Store) FinishProviderActionContext(ctx context.Context, action ProviderAction, status, code, outcome string) (ProviderAction, error) {
	if status != emailtags.StatusApplied && status != emailtags.StatusFailed && status != emailtags.StatusUnknown {
		return action, errors.New("invalid provider action status")
	}
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		result, err := tx.ExecContext(ctx, `UPDATE provider_actions SET status=?,last_error=?,outcome_json=?,updated_at=`+s.dialect.Now()+` WHERE source_id=? AND owner=? AND action_key=? AND status='unknown' AND attempts=?`, status, code, outcome, action.SourceID, action.Owner, action.ActionKey, action.Attempts)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("provider action attempt is no longer current")
		}
		action.Status, action.LastError, action.OutcomeJSON = status, code, outcome
		return tx.QueryRowContext(ctx, `SELECT updated_at FROM provider_actions WHERE source_id=? AND owner=? AND action_key=?`, action.SourceID, action.Owner, action.ActionKey).Scan(&action.UpdatedAt)
	})
	return action, err
}
