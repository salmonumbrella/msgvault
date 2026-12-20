package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ListDueVisualWaiters finds eligible owners whose claim is no
// longer active. Unlike the stale-publication sweep it also finds work that
// crashed before creating its first publication.
func (s *Store) ListDueVisualWaiters(ctx context.Context, generationID int64, now time.Time, messageTypes []string, sourceIDs []int64, limit int) ([]VisualOwner, error) {
	if generationID <= 0 || now.IsZero() || limit < 1 || limit > 1000 {
		return nil, errors.New("invalid visual waiter query")
	}
	types := normalizedVisualMessageTypes(messageTypes)
	sources, err := normalizedVisualSourceIDs(sourceIDs)
	if err != nil {
		return nil, err
	}
	where := `vw.generation_id=? AND vw.next_attempt_at<=?
		AND ` + visualPolicyOwnerCurrentSQL("vw") + `
		AND NOT EXISTS (SELECT 1 FROM visual_work_claims wc
		 WHERE wc.generation_id=vw.generation_id AND wc.message_id=vw.message_id
		 AND wc.blob_hash=vw.blob_hash AND wc.media_input_key=vw.media_input_key
		 AND wc.proposed_revision=vw.proposed_revision AND wc.fencing_token=vw.fencing_token
		 AND wc.lease_expires_at>?)`
	args := []any{generationID, now.UTC(), now.UTC()}
	if len(types) > 0 {
		where += " AND LOWER(TRIM(m.message_type)) IN (" + sqlPlaceholders(len(types)) + ")"
		for _, value := range types {
			args = append(args, value)
		}
	}
	if len(sources) > 0 {
		where += " AND m.source_id IN (" + sqlPlaceholders(len(sources)) + ")"
		for _, value := range sources {
			args = append(args, value)
		}
	}
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, s.dialect.Rebind(`SELECT vw.message_id,vw.blob_hash,vw.media_input_key
		FROM visual_work_waiters vw
		JOIN visual_generations g ON g.id=vw.generation_id
		JOIN messages m ON m.id=vw.message_id
		WHERE `+where+`
		ORDER BY vw.next_attempt_at,vw.message_id,vw.blob_hash,vw.media_input_key LIMIT ?`), args...)
	if err != nil {
		return nil, fmt.Errorf("list due visual waiters: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var owners []VisualOwner
	for rows.Next() {
		var owner VisualOwner
		if err := rows.Scan(&owner.MessageID, &owner.BlobHash, &owner.MediaInputKey); err != nil {
			return nil, err
		}
		owners = append(owners, owner)
	}
	return owners, rows.Err()
}

// DeferredVisualOwners finds followers still waiting on a producer. An owner
// edit invalidates its reference, allowing immediate evaluation of the new
// input. Ordinary claims have no input key and use their own lease instead.
func (s *Store) DeferredVisualOwners(ctx context.Context, generationID int64, candidates []VisualCandidate, now time.Time) (map[VisualOwner]bool, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	args := []any{generationID, now.UTC()}
	seen := make(map[int64]bool)
	for _, candidate := range candidates {
		if id := candidate.Owner.MessageID; !seen[id] {
			args = append(args, id)
			seen[id] = true
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT vw.message_id,vw.blob_hash,vw.media_input_key
		FROM visual_work_waiters vw JOIN visual_shared_input_refs r
		  ON r.generation_id=vw.generation_id AND r.message_id=vw.message_id
		  AND r.blob_hash=vw.blob_hash AND r.media_input_key=vw.media_input_key
		  AND r.input_key=vw.input_key AND r.revision=vw.proposed_revision
		WHERE vw.generation_id=? AND vw.next_attempt_at>? AND vw.message_id IN (`+sqlPlaceholders(len(seen))+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	deferred := make(map[VisualOwner]bool)
	for rows.Next() {
		var owner VisualOwner
		if err := rows.Scan(&owner.MessageID, &owner.BlobHash, &owner.MediaInputKey); err != nil {
			return nil, err
		}
		deferred[owner] = true
	}
	return deferred, rows.Err()
}

// HasVisualWaiter only selects a retry candidate. Resolution requires a fresh
// owner claim so a concurrent claimant cannot lose its retry row.
func (s *Store) HasVisualWaiter(ctx context.Context, generationID int64, owner VisualOwner) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, s.dialect.Rebind(`SELECT EXISTS (SELECT 1 FROM visual_work_waiters
		 WHERE generation_id=? AND message_id=? AND blob_hash=? AND media_input_key=?)`),
		generationID, owner.MessageID, owner.BlobHash, owner.MediaInputKey).Scan(&exists)
	return exists, err
}

// PruneInvalidVisualWaiters is called during source replay, before its page is
// acknowledged. Policy maintenance uses the same live-authority predicate.
func (s *Store) PruneInvalidVisualWaiters(ctx context.Context, generationID int64, messageIDs []int64) error {
	ids, err := normalizedPositiveIDs(messageIDs, 10000)
	if err != nil || len(ids) == 0 {
		return err
	}
	args := []any{generationID}
	for _, id := range ids {
		args = append(args, id)
	}
	return s.withConversationPolicySourceMaintenanceGate(ctx, func(tx *loggedTx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM visual_work_waiters
		 WHERE (generation_id,message_id,blob_hash,media_input_key,waiter_token) IN (
		 SELECT vw.generation_id,vw.message_id,vw.blob_hash,vw.media_input_key,vw.waiter_token
		 FROM visual_work_waiters vw JOIN visual_generations g ON g.id=vw.generation_id
		 WHERE vw.generation_id=? AND vw.message_id IN (`+sqlPlaceholders(len(ids))+`)
		 AND NOT (`+visualPolicyOwnerCurrentSQL("vw")+`))`, args...)
		return err
	})
}

// PruneInvalidVisualWaiterPage bounds cleanup of claim-only owners that no
// longer occur in the attachment journal or a publication page.
func (s *Store) PruneInvalidVisualWaiterPage(ctx context.Context, generationID int64, limit int) error {
	if generationID <= 0 || limit < 1 || limit > 1000 {
		return errors.New("invalid visual waiter cleanup page")
	}
	return s.withConversationPolicySourceMaintenanceGate(ctx, func(tx *loggedTx) error {
		_, err := tx.ExecContext(ctx, `DELETE FROM visual_work_waiters
		 WHERE (generation_id,message_id,blob_hash,media_input_key,waiter_token) IN (
		 SELECT vw.generation_id,vw.message_id,vw.blob_hash,vw.media_input_key,vw.waiter_token
		 FROM visual_work_waiters vw JOIN visual_generations g ON g.id=vw.generation_id
		 WHERE vw.generation_id=? AND NOT (`+visualPolicyOwnerCurrentSQL("vw")+`)
		 ORDER BY vw.message_id,vw.blob_hash,vw.media_input_key LIMIT ?)`, generationID, limit)
		return err
	})
}
