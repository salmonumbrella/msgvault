package store

import (
	"context"
	"strings"
	"time"
)

// ConversationStateColumn describes an exported provider state column.
type ConversationStateColumn struct {
	Name, Type, Default, Expression string
}

const conversationStateNull = "NULL"

// ConversationInboxStateSQL projects the state from the observation joined as obs.
const ConversationInboxStateSQL = "CASE WHEN obs.is_archived THEN 'outside' WHEN NOT obs.is_archived THEN 'inbox' ELSE 'unknown' END"

// ConversationReadStateSQL projects the state from the observation joined as obs.
const ConversationReadStateSQL = "CASE WHEN obs.unread_count > 0 OR obs.marked_unread THEN 'unread' WHEN obs.unread_count = 0 THEN 'read' ELSE 'unknown' END"

// ConversationStateColumns defines the shared export schema and SQL projections.
var ConversationStateColumns = []ConversationStateColumn{
	{"inbox_state", "VARCHAR", "'unknown'", ConversationInboxStateSQL},
	{"read_state", "VARCHAR", "'unknown'", ConversationReadStateSQL},
	{"unread_count", "BIGINT", conversationStateNull, "obs.unread_count"},
	{"unread_mentions_count", "BIGINT", conversationStateNull, "obs.unread_mentions_count"},
	{"is_muted", "BOOLEAN", conversationStateNull, "obs.is_muted"},
	{"is_low_priority", "BOOLEAN", conversationStateNull, "obs.is_low_priority"},
	{"is_pinned", "BOOLEAN", conversationStateNull, "obs.is_pinned"},
}

// ConversationStateSQL projects the nullable provider facts joined as obs.
var ConversationStateSQL = func() string {
	fields := make([]string, 0, len(ConversationStateColumns))
	for _, c := range ConversationStateColumns {
		fields = append(fields, c.Expression+" AS "+c.Name)
	}
	return strings.Join(fields, ", ")
}()

// ProviderConversationObservation holds one complete report. Nil fields clear
// previously reported values rather than defaulting to zero or false.
type ProviderConversationObservation struct {
	SourceConversationID                                       string
	IsArchived, MarkedUnread, IsLowPriority, IsMuted, IsPinned *bool
	UnreadCount, UnreadMentionsCount                           *int64
}

// SourceConversationObservationsContext maps each provider conversation ID to whether it has an observation.
func (s *Store) SourceConversationObservationsContext(ctx context.Context, sourceID int64) (map[string]bool, error) {
	if err := s.requireSyncSource(sourceID); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, s.dialect.Rebind(`SELECT c.source_conversation_id, o.conversation_id IS NOT NULL
 FROM conversations c LEFT JOIN provider_conversation_observations o ON o.conversation_id=c.id
 WHERE c.source_id=? AND c.source_conversation_id <> ''`), sourceID)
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

// ObserveProviderConversationsContext locks the source,
// replaces all reported fields (including NULLs), and removes only confirmed IDs.
func (s *Store) ObserveProviderConversationsContext(
	ctx context.Context, sourceID int64, at time.Time,
	seen []ProviderConversationObservation, gone []string,
) error {
	if err := s.requireSyncSource(sourceID); err != nil {
		return err
	}
	// Lock the source so an account merge cannot split a replacement.
	lock := func(tx *loggedTx) error { return s.lockSyncSourceTx(ctx, tx, sourceID) }
	return s.withTxLockedContext(ctx, nil, lock, func(tx *loggedTx) error {
		for _, o := range seen {
			_, err := tx.ExecContext(ctx, `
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
		}
		for _, id := range gone {
			_, err := tx.ExecContext(ctx, `DELETE FROM provider_conversation_observations WHERE changed_at<=? AND conversation_id IN
 (SELECT id FROM conversations WHERE source_id=? AND source_conversation_id=?)`, at.UTC(), sourceID, id)
			if err != nil {
				return err
			}
		}
		return nil
	})
}
