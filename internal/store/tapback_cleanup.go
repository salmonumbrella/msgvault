package store

import (
	"context"
	"errors"
	"regexp"
	"slices"
)

var tapbackBatch = regexp.MustCompile(`^tapbacks-[0-9]{8}-[0-9]{6}-[0-9a-f]{8}$`)

// HideTapbacks marks only still-visible messages from the verified source.
func (s *Store) HideTapbacks(ctx context.Context, sourceID int64, ids []int64, batch string) (int64, error) {
	if !tapbackBatch.MatchString(batch) {
		return 0, errors.New("invalid tapback cleanup batch")
	}
	// A non-object cannot carry an undo marker. Leave it visible.
	object := `json_type(metadata) = 'object'`
	setBatch := `json_set(COALESCE(metadata, '{}'), '$.tapback_cleanup_batch', ?)`
	if s.IsPostgreSQL() {
		object = `jsonb_typeof(metadata) = 'object'`
		setBatch = `jsonb_set(COALESCE(metadata, '{}'), '{tapback_cleanup_batch}', to_jsonb(?::text))`
	}
	var count int64
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		for chunk := range slices.Chunk(ids, 500) {
			result, err := tx.ExecContext(ctx, `
				UPDATE messages SET deleted_at=CURRENT_TIMESTAMP, metadata=`+setBatch+`
				WHERE source_id=? AND deleted_at IS NULL AND delete_batch_id IS NULL
				  AND (metadata IS NULL OR `+object+`)
				  AND id IN (`+sqlPlaceholders(len(chunk))+`)`,
				append([]any{batch, sourceID}, int64sToAny(chunk)...)...)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			count += n
		}
		if count == 0 {
			return nil
		}
		if err := s.recomputeConversationStatsWith(boundQuerier{ctx: ctx, q: tx}, s.tapbackConversations(), batch); err != nil {
			return err
		}
		return s.journalDedupChange(ctx, tx, count)
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}

func (s *Store) tapbackBatchWhere() string {
	value := `metadata ->> 'tapback_cleanup_batch'`
	if !s.IsPostgreSQL() {
		value = "CASE WHEN json_valid(metadata) THEN " + value + " END"
	}
	return "delete_batch_id IS NULL AND " + value + " = ?"
}

func (s *Store) tapbackConversations() string {
	return "id IN (SELECT conversation_id FROM messages WHERE " + s.tapbackBatchWhere() + ")"
}

// UndoTapbacks follows the exact batch even if the source was merged.
func (s *Store) UndoTapbacks(ctx context.Context, batch string) (int64, error) {
	if !tapbackBatch.MatchString(batch) {
		return 0, errors.New("invalid tapback cleanup batch")
	}
	removeBatch := `json_remove(metadata, '$.tapback_cleanup_batch')`
	if s.IsPostgreSQL() {
		removeBatch = `metadata - 'tapback_cleanup_batch'`
	}
	var count int64
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		result, err := tx.ExecContext(ctx, "UPDATE messages SET deleted_at=NULL WHERE deleted_at IS NOT NULL AND "+s.tapbackBatchWhere(), batch)
		if err != nil {
			return err
		}
		count, err = result.RowsAffected()
		if err != nil || count == 0 {
			return err
		}
		// Keep the marker until the restored conversations have been recounted.
		if err := s.recomputeConversationStatsWith(boundQuerier{ctx: ctx, q: tx}, s.tapbackConversations(), batch); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE messages SET metadata="+removeBatch+" WHERE "+s.tapbackBatchWhere(), batch); err != nil {
			return err
		}
		return s.journalDedupChange(ctx, tx, count)
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
