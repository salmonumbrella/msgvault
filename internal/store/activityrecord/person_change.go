package activityrecord

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"strconv"

	"go.kenn.io/msgvault/internal/store/dbcore"
)

const ParticipantCursorPrefix = "activity_spine_cursor_participant:"
const ParticipantCursorSQL = `substr(key, 1, length('` + ParticipantCursorPrefix + `')) = '` + ParticipantCursorPrefix + `'`

type ProjectionProgress struct {
	Token   string `json:"token"`
	AfterID int64  `json:"after_id"`
}

// RecordPersonChange pairs with one identity bump under the identity lock.
// Keep analytics invalidation and reject in-flight batches without expiring
// every projected event. Pass zero for deletion or already marked contacts.
func RecordPersonChange(ctx context.Context, tx dbcore.BoundTx, personID int64, participants []int64) error {
	var token string
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO archive_metadata (key,value) VALUES ('activity_person_changes','1')
		ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(archive_metadata.value AS BIGINT) + 1 AS TEXT)
		RETURNING value`).Scan(&token); err != nil {
		return fmt.Errorf("record activity person change: %w", err)
	}
	if len(participants) == 0 {
		return nil
	}
	// With no spine yet, normal projection will see the new bindings.
	var projected bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM activity_events)`).Scan(&projected); err != nil || !projected {
		return err
	}
	value, err := json.Marshal(ProjectionProgress{Token: token})
	if err != nil {
		return err
	}
	for _, id := range participants {
		if err := dbcore.SetMetadataValue(ctx, tx, ParticipantCursorPrefix+strconv.FormatInt(id, 10), string(value)); err != nil {
			return err
		}
	}
	if len(participants) > 1 {
		// The new token identifies just this change. UNION counts each address
		// once even when it appears in several roles on the same message.
		_, err = tx.ExecContext(ctx, `
			WITH changed AS (
				SELECT CAST(substr(key, length('`+ParticipantCursorPrefix+`') + 1) AS BIGINT) AS id
				FROM archive_metadata WHERE `+ParticipantCursorSQL+` AND value = ?
			), roles AS (
				SELECT id, sender_id FROM messages WHERE sender_id IN (SELECT id FROM changed)
				UNION
				SELECT message_id, participant_id FROM message_recipients WHERE participant_id IN (SELECT id FROM changed)
				UNION
				SELECT m.id, cp.participant_id FROM conversation_participants cp
				JOIN messages m ON m.conversation_id = cp.conversation_id
				WHERE cp.participant_id IN (SELECT id FROM changed)
				  AND NOT EXISTS (SELECT 1 FROM message_recipients mr
					WHERE mr.message_id = m.id AND mr.recipient_type IN ('to', 'cc', 'bcc'))
			)
			UPDATE person_contact_state SET dirty_at = `+tx.Now()+`
			WHERE person_id IN (SELECT person_id FROM activity_event_persons
				WHERE message_id IN (SELECT id FROM roles GROUP BY id HAVING COUNT(*) > 1))`, string(value))
		if err != nil {
			return fmt.Errorf("mark shared activity contacts: %w", err)
		}
	}
	if personID == 0 {
		return nil
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO person_contact_state (person_id, dirty_at)
		VALUES (?, `+tx.Now()+`) ON CONFLICT(person_id) DO UPDATE SET dirty_at = excluded.dirty_at`, personID)
	return err
}

// CurrentRevisions reads the same snapshot as candidate loading. Only the
// batch fence needs the person change count, never the persisted epoch.
func CurrentRevisions(ctx context.Context, q dbcore.RowQuerier) (Revisions, int64, error) {
	var rev Revisions
	var changes int64
	err := q.QueryRowContext(ctx, CandidateStateCTE+`
		SELECT identity_revision, account_identity_revision, person_changes FROM activity_current_state`).Scan(&rev.IdentityRevision, &rev.AccountIdentityRevision, &changes)
	return rev, changes, err
}
