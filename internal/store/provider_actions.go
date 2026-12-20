package store

import (
	"context"
	"encoding/json/v2"
	"errors"
	"time"

	"go.kenn.io/msgvault/internal/emailtags"
)

type ProviderAction struct {
	Receipt emailtags.Receipt
	Outcome string
}

const receiptColumns = "actor,request_json,status,attempts,last_error,created_at_us,updated_at_us"

func scanReceipt(scan func(...any) error, r *emailtags.Receipt, outcome *string) error {
	var request string
	fields := []any{&r.Actor, &request, &r.Status, &r.Attempts, &r.LastError, &r.CreatedAt, &r.UpdatedAt}
	if outcome != nil {
		fields = append(fields, outcome)
	}
	if err := scan(fields...); err != nil {
		return err
	}
	return json.Unmarshal([]byte(request), &r.Action)
}

// BeginProviderActionContext runs under source ownership. Commit the intent
// separately so a crash before the claim leaves a safely retryable pending row.
func (s *Store) BeginProviderActionContext(ctx context.Context, actor string, action emailtags.Action) (*ProviderAction, bool, error) {
	request, err := json.Marshal(action)
	if err != nil {
		return nil, false, err
	}
	now := time.Now().UnixMicro()
	_, err = s.db.ExecContext(ctx, `INSERT INTO provider_actions
 (actor,action_key,source_id,message_id,chat_id,account,provider,provider_message_id,kind,request_json,status,created_at_us,updated_at_us)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(action_key,actor) DO NOTHING`, actor, action.Key, action.SourceID, action.MessageID, action.ChatID, action.Account, action.Provider, action.ProviderMessageID, action.Kind, string(request), emailtags.Pending, now, now)
	if err != nil {
		return nil, false, err
	}
	p := &ProviderAction{}
	r := &p.Receipt
	row := s.db.QueryRowContext(ctx, "SELECT "+receiptColumns+",outcome_json FROM provider_actions WHERE actor=? AND action_key=?", actor, action.Key)
	if err := scanReceipt(row.Scan, r, &p.Outcome); err != nil {
		return nil, false, err
	}
	if !action.SameStep(r.Action) {
		return nil, false, emailtags.Failure("action_conflict", "action_key already identifies a different step", nil, nil)
	}
	switch r.Status {
	case emailtags.Applied, emailtags.Unknown:
		return p, false, nil
	case emailtags.Pending, emailtags.Failed:
	default:
		return nil, false, errors.New("invalid provider action status")
	}
	next := *r
	next.Status, next.Attempts, next.LastError = emailtags.Unknown, r.Attempts+1, ""
	if err := s.updateProviderAction(ctx, p, next, ""); err != nil {
		return nil, false, err
	}
	return p, true, nil
}

func (s *Store) FinishProviderActionContext(ctx context.Context, p *ProviderAction, status, code, outcome string) error {
	next := p.Receipt
	if next.Status != emailtags.Unknown {
		return errors.New("provider action not claimed")
	}
	next.Status, next.LastError = status, code
	return s.updateProviderAction(ctx, p, next, outcome)
}

func (s *Store) updateProviderAction(ctx context.Context, p *ProviderAction, next emailtags.Receipt, outcome string) error {
	next.UpdatedAt = time.Now().UnixMicro()
	result, err := s.db.ExecContext(ctx, `UPDATE provider_actions SET status=?,attempts=?,last_error=?,updated_at_us=?,outcome_json=?
 WHERE actor=? AND action_key=? AND status=? AND attempts=?`, next.Status, next.Attempts, next.LastError, next.UpdatedAt, outcome, p.Receipt.Actor, next.Key, p.Receipt.Status, p.Receipt.Attempts)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return errors.New("provider action claim changed")
	}
	p.Receipt, p.Outcome = next, outcome
	return nil
}

func providerActionScope(messageID int64, actor string, target emailtags.Action) (string, []any) {
	query := "SELECT " + receiptColumns + " FROM provider_actions WHERE 1=1"
	var args []any
	if actor != "" {
		query += " AND actor=? AND kind='archive'"
		args = append(args, actor)
	}
	if messageID != 0 {
		query += " AND source_id=? AND chat_id=? AND account=? AND provider=?"
		args = append(args, target.SourceID, target.ChatID, target.Account, target.Provider)
		// IMAP relocation preserves the archive ID but changes the mailbox and UID.
		if actor != "" || target.Provider != "imap" || target.ChatID != "" {
			query += " AND provider_message_id=?"
			args = append(args, target.ProviderMessageID)
		}
		if target.ChatID == "" {
			query += " AND message_id=?"
			args = append(args, messageID)
		}
	}
	return query, args
}

func (s *Store) ListProviderActionsContext(ctx context.Context, q emailtags.ActionQuery, actor string, target emailtags.Action) (*emailtags.ActionList, error) {
	query, args := providerActionScope(q.MessageID, actor, target)
	if q.Key != "" {
		query += " AND action_key=?"
		args = append(args, q.Key)
	}
	if q.Failed {
		query += " AND status='failed'"
	}
	query += " ORDER BY updated_at_us DESC,actor,action_key LIMIT ? OFFSET ?"
	rows, err := s.db.QueryContext(ctx, query, append(args, q.Limit, q.Offset)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	list := &emailtags.ActionList{Actions: []emailtags.Receipt{}}
	for rows.Next() {
		var r emailtags.Receipt
		if err := scanReceipt(rows.Scan, &r, nil); err != nil {
			return nil, err
		}
		list.Actions = append(list.Actions, r)
	}
	return list, rows.Err()
}
