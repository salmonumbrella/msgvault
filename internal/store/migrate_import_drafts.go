package store

import (
	"context"
	"errors"
	"slices"

	"go.kenn.io/msgvault/internal/mime"
)

func (s *Store) migrateImportDrafts(ctx context.Context) error {
	// A Maildir folder named DRAFT shares the flag label. Require a separate folder.
	_, err := s.db.ExecContext(ctx, `UPDATE messages SET is_sent = FALSE
		WHERE is_sent IS NOT FALSE AND source_id IN (SELECT id FROM sources WHERE source_type = 'maildir')
		AND id IN (SELECT ml.message_id FROM message_labels ml JOIN labels l ON l.id = ml.label_id
			WHERE l.name = 'DRAFT' AND l.label_type = 'system' AND EXISTS (
				SELECT 1 FROM message_labels other JOIN labels folder ON folder.id = other.label_id
				WHERE other.message_id = ml.message_id AND other.label_id <> ml.label_id
				  AND folder.label_type = 'user'))`)
	if err != nil {
		return err
	}

	// Older mbox imports lack labels. Check the original header only for mbox IDs,
	// excluding IMAP mailbox|uid IDs that can preserve inherited Gmail headers.
	rows, err := s.db.QueryContext(ctx, `SELECT m.id FROM messages m
		WHERE m.is_sent IS NOT FALSE AND m.source_message_id LIKE 'mbox-%'
		  AND m.source_message_id NOT LIKE '%|%'`)
	if err != nil {
		return err
	}
	ids, err := scanInt64Rows(rows)
	_ = rows.Close()
	if err != nil {
		return err
	}
	for _, id := range ids {
		header, err := s.MessageHeaderBlockContext(ctx, id)
		if errors.As(err, new(messageHeaderDecodeError)) {
			continue
		}
		if err != nil {
			return err
		}
		if slices.Contains(mime.ParseGmailLabels(header), "Drafts") {
			if _, err := s.db.ExecContext(ctx, `UPDATE messages SET is_sent = FALSE WHERE id = ? AND is_sent IS NOT FALSE`, id); err != nil {
				return err
			}
		}
	}
	return nil
}
