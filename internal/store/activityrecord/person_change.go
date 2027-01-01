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
