package activityrecord

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"maps"
	"slices"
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
// every projected event. Group changed participants by person, using zero for deletion.
func RecordPersonChange(ctx context.Context, tx dbcore.BoundTx, changes map[int64][]int64) error {
	var token string
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO archive_metadata (key,value) VALUES ('activity_person_changes','1')
		ON CONFLICT(key) DO UPDATE SET value = CAST(CAST(archive_metadata.value AS BIGINT) + 1 AS TEXT)
		RETURNING value`).Scan(&token); err != nil {
		return fmt.Errorf("record activity person change: %w", err)
	}
	if len(changes) == 0 {
		return nil
	}
	// With no spine yet, normal projection will see the new bindings.
	var projected bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM activity_events)`).Scan(&projected); err != nil || !projected {
		return err
	}
	for _, personID := range slices.Sorted(maps.Keys(changes)) {
		if len(changes[personID]) == 0 {
			continue
		}
		if err := recordMemberChange(ctx, tx, token, personID, changes[personID]); err != nil {
			return err
		}
	}
	return nil
}

func recordMemberChange(ctx context.Context, tx dbcore.BoundTx, token string, personID int64, participants []int64) error {
	value, err := json.Marshal(ProjectionProgress{Token: token + ":" + strconv.FormatInt(personID, 10)})
	if err != nil {
		return err
	}
	for _, id := range participants {
		if err := dbcore.SetMetadataValue(ctx, tx, ParticipantCursorPrefix+strconv.FormatInt(id, 10), string(value)); err != nil {
			return err
		}
	}
	// Replay only changed addresses. An outbound audience can also change
	// when a changed address and a retained one occur on the same message.
	shared := len(participants) > 1
	if !shared {
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM person_participants
			WHERE person_id = ? AND participant_id <> ?)`, personID, participants[0]).Scan(&shared); err != nil {
			return err
		}
	}
	if shared {
		_, err = tx.ExecContext(ctx, `
			WITH changed AS (
				SELECT CAST(substr(key, length('`+ParticipantCursorPrefix+`') + 1) AS BIGINT) AS id
				FROM archive_metadata WHERE `+ParticipantCursorSQL+` AND value = ?
			), members AS (
				SELECT id FROM changed
				UNION SELECT participant_id FROM person_participants WHERE person_id = ?
			), roles(id, participant_id) AS (
				SELECT id, sender_id FROM messages WHERE sender_id IN (SELECT id FROM members)
				UNION
				SELECT message_id, participant_id FROM message_recipients WHERE participant_id IN (SELECT id FROM members)
				UNION
				SELECT m.id, cp.participant_id FROM conversation_participants cp
				JOIN messages m ON m.conversation_id = cp.conversation_id
				WHERE cp.participant_id IN (SELECT id FROM members)
				  AND NOT EXISTS (SELECT 1 FROM message_recipients mr
					WHERE mr.message_id = m.id AND mr.recipient_type IN ('to', 'cc', 'bcc'))
			)
			UPDATE person_contact_state SET dirty_at = `+tx.Now()+`
			WHERE person_id IN (SELECT person_id FROM activity_event_persons
				WHERE message_id IN (
					SELECT r.id FROM roles r JOIN activity_events e ON e.message_id = r.id
					WHERE e.direction = 'outbound'
					GROUP BY r.id HAVING COUNT(*) > 1
					  AND COUNT(CASE WHEN r.participant_id IN (SELECT id FROM changed) THEN 1 END) > 0
				))`, string(value), personID)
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
