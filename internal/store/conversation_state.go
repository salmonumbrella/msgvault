package store

import (
	"context"
	"errors"
	"time"
)

// ConversationStateSQL projects the nullable provider facts joined as obs.
const ConversationStateSQL = `
 CASE WHEN obs.is_archived THEN 'outside'
      WHEN NOT obs.is_archived THEN 'inbox'
      ELSE 'unknown' END AS inbox_state,
 CASE WHEN obs.unread_count > 0 OR obs.marked_unread THEN 'unread'
      WHEN obs.unread_count = 0 THEN 'read'
      ELSE 'unknown' END AS read_state,
 obs.unread_count, obs.unread_mentions_count, obs.is_muted, obs.is_low_priority, obs.is_pinned`

// ProviderConversationObservation holds one complete report. Nil fields clear
// previously reported values rather than defaulting to zero or false.
type ProviderConversationObservation struct {
	SourceConversationID                                       string
	IsArchived, MarkedUnread, IsLowPriority, IsMuted, IsPinned *bool
	UnreadCount, UnreadMentionsCount                           *int64
}

// ProviderConversationIDsContext maps stored provider IDs to whether they have state.
func (s *Store) ProviderConversationIDsContext(ctx context.Context, sourceID int64) (map[string]bool, error) {
	if err := s.requireSyncSource(sourceID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT c.source_conversation_id, o.conversation_id IS NOT NULL
 FROM conversations c LEFT JOIN provider_conversation_observations o ON o.conversation_id=c.id
 WHERE c.source_id=? AND c.source_conversation_id <> '' AND c.source_conversation_id NOT LIKE 'msgvault-archive:%'`, sourceID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	ids := map[string]bool{}
	for rows.Next() {
		var id string
		var observed bool
		if err := rows.Scan(&id, &observed); err != nil {
			return nil, err
		}
		ids[id] = observed
	}
	return ids, rows.Err()
}

// ErrBeeperObservationSkipped indicates that the source cannot accept live state.
var ErrBeeperObservationSkipped = errors.New("Beeper source is ineligible for conversation state")

// ObserveBeeperConversationsContext checks account eligibility under the source
// lock so a merge cannot split a replacement. Callers must hold the exclusive
// daemon operation gate from the first provider read through persistence.
// Deleting an observation also removes its timestamp guard against older writes.
func (s *Store) ObserveBeeperConversationsContext(
	ctx context.Context, sourceID int64, account string, at time.Time,
	seen []ProviderConversationObservation, gone []string,
) (bool, error) {
	check := func(tx *loggedTx) error {
		var eligible bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM sources s LEFT JOIN source_settings ss ON ss.source_id=s.id
			WHERE s.id=? AND s.source_type='beeper' AND s.identifier=?
				AND NOT COALESCE(ss.history_only,FALSE) AND ss.merged_into_source_id IS NULL
				AND NOT EXISTS (SELECT 1 FROM archive_metadata WHERE key=?)
		)`, sourceID, account, BeeperReanchorMarkerKey(sourceID)).Scan(&eligible); err != nil {
			return err
		}
		if !eligible {
			return ErrBeeperObservationSkipped
		}
		return nil
	}
	return s.observeProviderConversationsContext(ctx, sourceID, at, seen, gone, check)
}

// observeProviderConversationsContext checks eligibility under the source lock,
// replaces all reported fields (including NULLs), and removes only confirmed IDs.
func (s *Store) observeProviderConversationsContext(
	ctx context.Context, sourceID int64, at time.Time,
	seen []ProviderConversationObservation, gone []string, check func(*loggedTx) error,
) (bool, error) {
	if err := s.requireSyncSource(sourceID); err != nil {
		return false, err
	}
	changed := false
	// The scheduled pass has no sync generation. It still needs a transaction
	// and the source lock so an account merge cannot split a replacement.
	lock := func(tx *loggedTx) error { return s.lockSyncSourceTx(ctx, tx, sourceID) }
	err := s.withTxLockedContext(ctx, nil, lock, func(tx *loggedTx) error {
		if err := check(tx); err != nil {
			return err
		}
		for _, o := range seen {
			res, err := tx.ExecContext(ctx, `
				INSERT INTO provider_conversation_observations AS old (
					conversation_id, is_archived, unread_count, marked_unread, unread_mentions_count,
					is_low_priority, is_muted, is_pinned, changed_at
				)
				SELECT id, ?, ?, ?, ?, ?, ?, ?, ? FROM conversations
				WHERE source_id = ? AND source_conversation_id = ?
				ON CONFLICT(conversation_id) DO UPDATE SET
					is_archived = excluded.is_archived,
					unread_count = excluded.unread_count,
					marked_unread = excluded.marked_unread,
					unread_mentions_count = excluded.unread_mentions_count,
					is_low_priority = excluded.is_low_priority,
					is_muted = excluded.is_muted,
					is_pinned = excluded.is_pinned,
					changed_at = excluded.changed_at
				WHERE old.changed_at <= excluded.changed_at AND (
					old.is_archived IS DISTINCT FROM excluded.is_archived OR
					old.unread_count IS DISTINCT FROM excluded.unread_count OR
					old.marked_unread IS DISTINCT FROM excluded.marked_unread OR
					old.unread_mentions_count IS DISTINCT FROM excluded.unread_mentions_count OR
					old.is_low_priority IS DISTINCT FROM excluded.is_low_priority OR
					old.is_muted IS DISTINCT FROM excluded.is_muted OR
					old.is_pinned IS DISTINCT FROM excluded.is_pinned
				)`,
				o.IsArchived, o.UnreadCount, o.MarkedUnread, o.UnreadMentionsCount, o.IsLowPriority, o.IsMuted, o.IsPinned, at.UTC(), sourceID, o.SourceConversationID)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			changed = changed || n > 0
		}
		for _, id := range gone {
			res, err := tx.ExecContext(ctx, `DELETE FROM provider_conversation_observations WHERE changed_at<=? AND conversation_id IN
 (SELECT id FROM conversations WHERE source_id=? AND source_conversation_id=?)`, at.UTC(), sourceID, id)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			changed = changed || n > 0
		}
		return nil
	})
	return changed && err == nil, err
}
