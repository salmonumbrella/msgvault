package activityrepo

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"go.kenn.io/msgvault/internal/store/activityrecord"
	"go.kenn.io/msgvault/internal/store/dbcore"
)

type ProjectionQueueItem struct {
	MessageID int64
	Revision  int64
}

func (r *Repository) ListActivityProjectionQueueContext(
	ctx context.Context, limit int,
) ([]ProjectionQueueItem, error) {
	if limit <= 0 {
		return []ProjectionQueueItem{}, nil
	}
	rows, err := r.db.QueryContext(ctx, `
		SELECT message_id, revision
		FROM activity_projection_queue
		WHERE revision > processed_revision
		ORDER BY message_id
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("list activity projection queue: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]ProjectionQueueItem, 0, limit)
	for rows.Next() {
		var item ProjectionQueueItem
		if err := rows.Scan(&item.MessageID, &item.Revision); err != nil {
			return nil, fmt.Errorf("scan activity projection queue: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate activity projection queue: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close activity projection queue: %w", err)
	}
	return items, nil
}

func (r *Repository) ActivityWatermarkContext(ctx context.Context) (int64, error) {
	return activityrecord.Watermark(ctx, r.db)
}

func (r *Repository) SetActivityWatermarkContext(ctx context.Context, messageID int64) error {
	if messageID < 0 {
		return fmt.Errorf("%w: watermark must be non-negative", activityrecord.ErrInvalid)
	}
	return r.owner.WriteOnce(ctx, func(tx dbcore.BoundTx) error {
		if err := tx.LockIdentityMutation(ctx); err != nil {
			return err
		}
		var value string
		err := tx.QueryRowContext(ctx,
			`SELECT value FROM archive_metadata WHERE key = ?`,
			activityrecord.WatermarkKey).Scan(&value)
		switch {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return fmt.Errorf("read archive metadata %q: %w",
				activityrecord.WatermarkKey, err)
		default:
			current, parseErr := strconv.ParseInt(value, 10, 64)
			if parseErr == nil && current >= messageID {
				return nil
			}
		}
		return dbcore.SetMetadataValue(ctx, tx,
			activityrecord.WatermarkKey, strconv.FormatInt(messageID, 10))
	})
}

// ActivityProjectionCursorContext reads a resumable pass's last committed
// message. An empty token reads the saved position regardless of its token.
// A nonempty token must match, so changed configuration starts a new pass.
func (r *Repository) ActivityProjectionCursorContext(ctx context.Context, pass, token string) (int64, error) {
	var value string
	err := r.db.QueryRowContext(ctx, `SELECT value FROM archive_metadata WHERE key = ?`, "activity_spine_cursor_"+pass).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read activity %s cursor: %w", pass, err)
	}
	var progress activityrecord.ProjectionProgress
	if err := json.Unmarshal([]byte(value), &progress); err != nil {
		return 0, fmt.Errorf("decode activity %s cursor: %w", pass, err)
	}
	if progress.AfterID < 0 {
		return 0, fmt.Errorf("%w: negative activity %s cursor", activityrecord.ErrInvalid, pass)
	}
	if token != "" && progress.Token != token {
		return 0, nil
	}
	return progress.AfterID, nil
}

// SetActivityProjectionCursorContext persists progress after a batch commits.
// A crash before this write only replays that batch; projection is idempotent.
func (r *Repository) SetActivityProjectionCursorContext(ctx context.Context, pass, token string, afterID int64) error {
	if afterID < 0 {
		return fmt.Errorf("%w: negative projection cursor", activityrecord.ErrInvalid)
	}
	value, err := json.Marshal(activityrecord.ProjectionProgress{Token: token, AfterID: afterID})
	if err != nil {
		return fmt.Errorf("encode activity cursor: %w", err)
	}
	return r.owner.WriteOnce(ctx, func(tx dbcore.BoundTx) error {
		return dbcore.SetMetadataValue(ctx, tx, "activity_spine_cursor_"+pass, string(value))
	})
}

const conversationExpandMessages = 1000

// ExpandActivityConversationQueueContext expands one bounded chunk of a dirty
// conversation. Identity coordination precedes marker and message queue locks
// so expansion serializes with source removal before either touches the queues.
// The return value reports whether a marker was claimed.
func (r *Repository) ExpandActivityConversationQueueContext(ctx context.Context, checkpoint func() error) (bool, error) {
	var pending bool
	if err := r.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM activity_projection_conversation_queue)`).Scan(&pending); err != nil {
		return false, fmt.Errorf("check activity conversation queue: %w", err)
	}
	if !pending {
		return false, nil
	}
	if err := checkpoint(); err != nil {
		return false, err
	}
	claimed := false
	err := r.db.RetryBusy(ctx, "expand activity conversation queue", func() error {
		claimed = false
		return r.owner.WriteWithSharedIdentity(ctx, func(tx dbcore.BoundTx) error {
			skipLocked := ""
			if r.db.IsPostgreSQL() {
				skipLocked = " FOR UPDATE SKIP LOCKED"
			}
			var conversationID, afterID int64
			err := tx.QueryRowContext(ctx, (`
				SELECT conversation_id, after_message_id FROM activity_projection_conversation_queue
				ORDER BY conversation_id LIMIT ?`+skipLocked), 1).Scan(&conversationID, &afterID)
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("claim activity conversation: %w", err)
			}
			claimed = true
			rows, err := tx.QueryContext(ctx, (activityrecord.RequeueSQL(`
				SELECT id, 1, CURRENT_TIMESTAMP FROM messages
				WHERE conversation_id = ? AND id > ? ORDER BY id LIMIT ?
			`) + ` RETURNING message_id`), conversationID, afterID, conversationExpandMessages)
			if err != nil {
				return fmt.Errorf("expand activity conversation: %w", err)
			}
			count := 0
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					_ = rows.Close()
					return fmt.Errorf("scan expanded activity message: %w", err)
				}
				afterID = max(afterID, id)
				count++
			}
			if err := rows.Close(); err != nil {
				return fmt.Errorf("close expanded activity messages: %w", err)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("read expanded activity messages: %w", err)
			}
			if count < conversationExpandMessages {
				_, err = tx.ExecContext(ctx, `DELETE FROM activity_projection_conversation_queue WHERE conversation_id = ?`, conversationID)
			} else {
				_, err = tx.ExecContext(ctx, `UPDATE activity_projection_conversation_queue SET after_message_id = ? WHERE conversation_id = ?`, afterID, conversationID)
			}
			if err != nil {
				return fmt.Errorf("checkpoint activity conversation: %w", err)
			}
			return nil
		})
	})
	return claimed, err
}

type ParticipantPage struct {
	MessageIDs []int64
	cursors    []participantCursor
}

type participantCursor struct {
	key, value string
	progress   activityrecord.ProjectionProgress
	lastID     int64
}

func (c *participantCursor) decode() (int64, error) {
	participant, _, _ := strings.Cut(c.key[len(activityrecord.ParticipantCursorPrefix):], ":")
	id, err := strconv.ParseInt(participant, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("parse participant cursor key: %w", err)
	}
	if err := json.Unmarshal([]byte(c.value), &c.progress); err != nil {
		return 0, fmt.Errorf("decode participant cursor: %w", err)
	}
	return id, nil
}

func (r *Repository) ParticipantPageContext(ctx context.Context, limit int) (ParticipantPage, bool, error) {
	var page ParticipantPage
	rows, err := r.db.QueryContext(ctx, `SELECT key, value FROM archive_metadata WHERE `+activityrecord.ParticipantCursorSQL+` ORDER BY key LIMIT ?`, limit)
	if err != nil {
		return page, false, fmt.Errorf("read participant cursors: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var c participantCursor
		if err := rows.Scan(&c.key, &c.value); err != nil {
			return page, false, err
		}
		page.cursors = append(page.cursors, c)
	}
	if err := rows.Err(); err != nil {
		return page, false, err
	}
	for i := range page.cursors {
		c := &page.cursors[i]
		id, err := c.decode()
		if err != nil {
			return page, false, err
		}
		ids, err := r.participantMessages(ctx, id, c.progress.AfterID, limit+1)
		if err != nil {
			return page, false, fmt.Errorf("load participant activity: %w", err)
		}
		if len(ids) > 0 {
			c.lastID = ids[len(ids)-1]
			page.MessageIDs = append(page.MessageIDs, ids...)
			slices.Sort(page.MessageIDs)
			page.MessageIDs = slices.Compact(page.MessageIDs)
			// Leave later cursors untouched once the page is full. A
			// message shared across pages can safely be replayed again.
			if len(page.MessageIDs) >= limit {
				page.MessageIDs = page.MessageIDs[:limit]
				page.cursors = page.cursors[:i+1]
				break
			}
		}
	}
	return page, len(page.cursors) > 0, nil
}

func (r *Repository) participantMessages(ctx context.Context, id, after int64, limit int) ([]int64, error) {
	// Bound each source before deduplicating messages shared by several roles.
	return dbcore.QueryIDs(ctx, r.db, nil, `
		WITH sent AS (
			SELECT m.id FROM messages m JOIN activity_events e ON e.message_id = m.id
			WHERE m.sender_id = ? AND m.id > ? ORDER BY m.id LIMIT ?
		), received AS (
			SELECT DISTINCT mr.message_id AS id FROM message_recipients mr
			WHERE mr.participant_id = ? AND mr.message_id > ? AND EXISTS (
				SELECT 1 FROM activity_events e WHERE e.message_id = mr.message_id)
			ORDER BY mr.message_id LIMIT ?
		), rooms AS (
			SELECT m.id FROM conversation_participants cp
			JOIN messages m ON m.conversation_id = cp.conversation_id
			JOIN activity_events e ON e.message_id = m.id
			WHERE cp.participant_id = ? AND m.id > ?
			  AND NOT EXISTS (SELECT 1 FROM message_recipients mr
				WHERE mr.message_id = m.id AND mr.recipient_type IN ('to', 'cc', 'bcc'))
			ORDER BY m.id LIMIT ?
		)
		SELECT id FROM sent UNION SELECT id FROM received UNION SELECT id FROM rooms
		ORDER BY id LIMIT ?`,
		id, after, limit, id, after, limit, id, after, limit, limit)
}

// AdvanceParticipantPageContext compares original values so a later save can restart any cursor.
func (r *Repository) AdvanceParticipantPageContext(ctx context.Context, page ParticipantPage) error {
	var last int64
	if len(page.MessageIDs) > 0 {
		last = page.MessageIDs[len(page.MessageIDs)-1]
	}
	return r.owner.WriteOnce(ctx, func(tx dbcore.BoundTx) error {
		for _, c := range page.cursors {
			if c.lastID <= last {
				if _, err := tx.ExecContext(ctx, `DELETE FROM archive_metadata WHERE key = ? AND value = ?`, c.key, c.value); err != nil {
					return err
				}
				continue
			}
			c.progress.AfterID = max(c.progress.AfterID, last)
			value, err := json.Marshal(c.progress)
			if err != nil {
				return fmt.Errorf("encode participant cursor: %w", err)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE archive_metadata SET value = ? WHERE key = ? AND value = ?`, string(value), c.key, c.value); err != nil {
				return err
			}
		}
		return nil
	})
}
