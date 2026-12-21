package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrMSMailDraftNotFound = errors.New("managed Graph draft not found")

// MSMailDraft retains only revision one. Sync owns subsequent Outlook content.
type MSMailDraft struct {
	DraftID    string `json:"draft_id,omitempty"`
	SourceID   int64  `json:"source_id"`
	ProviderID string `json:"provider_id,omitempty"`
	ChangeKey  string `json:"change_key,omitempty"`
	RawMIME    string `json:"raw_mime,omitempty"`
}

// PersistMSMailDraftContext records a receipt validated by msmail.Client.CreateDraft.
func (s *Store) PersistMSMailDraftContext(ctx context.Context, d MSMailDraft) (string, error) {
	if d.SourceID <= 0 || d.RawMIME == "" {
		return "", errors.New("incomplete Graph draft")
	}
	id, err := newManagedDraftID()
	if err != nil {
		return "", err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO msmail_drafts (draft_id, source_id, provider_id, change_key, raw_mime)
		VALUES (?, ?, ?, ?, ?)`, id, d.SourceID, d.ProviderID, d.ChangeKey, []byte(d.RawMIME))
	if err != nil {
		return "", err
	}
	return id, nil
}

func (s *Store) GetMSMailDraftContext(ctx context.Context, id string) (MSMailDraft, error) {
	d := MSMailDraft{DraftID: id}
	err := s.db.QueryRowContext(ctx, `SELECT source_id, provider_id, change_key, raw_mime FROM msmail_drafts WHERE draft_id = ?`, id).Scan(&d.SourceID, &d.ProviderID, &d.ChangeKey, &d.RawMIME)
	if errors.Is(err, sql.ErrNoRows) {
		return MSMailDraft{}, ErrMSMailDraftNotFound
	}
	return d, err
}
