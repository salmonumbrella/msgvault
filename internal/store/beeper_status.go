package store

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"time"
)

// BeeperRawFormat identifies the archived Beeper message JSON.
const BeeperRawFormat = "beeper_json"

// BeeperStatus records the last explicit report for each signal. Times are
// local sync observations, never receipt times or provider timestamps.
type BeeperStatus struct {
	SendStatus         string     `json:"send_status,omitempty"`
	SendObservedAt     *time.Time `json:"send_observed_at,omitzero"`
	DeliveredToAny     bool       `json:"delivered_to_any,omitzero" doc:"True when at least one recipient was listed as delivered."`
	DeliveryObservedAt *time.Time `json:"delivery_observed_at,omitzero"`
	SeenByAny          *bool      `json:"seen_by_any,omitzero" doc:"Whether Beeper reported any seen receipt. Omitted if unknown."`
	SeenObservedAt     *time.Time `json:"seen_observed_at,omitzero"`
}

// ValidBeeperSendStatus excludes error messages and unknown bridge states.
func ValidBeeperSendStatus(status string) bool {
	switch status {
	case "SUCCESS", "PENDING", "FAIL_RETRIABLE", "FAIL_PERMANENT":
		return true
	}
	return false
}

// ParseBeeperStatus projects only the known fields, even for imported metadata.
// Callers restrict the projection to source-confirmed outgoing Beeper rows.
func ParseBeeperStatus(metadata string) *BeeperStatus {
	fields, ok := decodeBeeperMetadata(metadata)
	if !ok || fields.Status.BeeperStatus == (BeeperStatus{}) {
		return nil
	}
	return &fields.Status.BeeperStatus
}

// Keep extensions at both levels separate from the public projection.
type beeperMetadata struct {
	Status struct {
		BeeperStatus

		Version jsontext.Value            `json:"version,omitzero"`
		Extra   map[string]jsontext.Value `json:",embed"`
	} `json:"beeper_status"`
	Extra map[string]jsontext.Value `json:",embed"`
}

func decodeBeeperMetadata(metadata string) (beeperMetadata, bool) {
	var fields beeperMetadata
	// Only the unversioned format is safe to interpret or update.
	if metadata != "" && (json.Unmarshal([]byte(metadata), &fields) != nil || fields.Status.Version != nil) {
		return beeperMetadata{}, false
	}
	s := &fields.Status.BeeperStatus
	if !ValidBeeperSendStatus(s.SendStatus) || s.SendObservedAt == nil || s.SendObservedAt.IsZero() {
		s.SendStatus = ""
		s.SendObservedAt = nil
	}
	if !s.DeliveredToAny || s.DeliveryObservedAt == nil || s.DeliveryObservedAt.IsZero() {
		s.DeliveredToAny = false
		s.DeliveryObservedAt = nil
	}
	if s.SeenByAny == nil || s.SeenObservedAt == nil || s.SeenObservedAt.IsZero() {
		s.SeenByAny = nil
		s.SeenObservedAt = nil
	}
	return fields, true
}

// mergeBeeperStatus timestamps changed signals independently. An absent
// report leaves the last observation intact. Opaque records stay untouched.
func mergeBeeperStatus(metadata string, report BeeperStatus, now time.Time) (string, bool, error) {
	fields, ok := decodeBeeperMetadata(metadata)
	if !ok {
		return metadata, false, nil
	}
	next := &fields.Status.BeeperStatus
	prior := *next
	if report.SendStatus != "" && report.SendStatus != prior.SendStatus {
		next.SendStatus = report.SendStatus
		next.SendObservedAt = &now
	}
	if report.DeliveredToAny && !prior.DeliveredToAny {
		next.DeliveredToAny = true
		next.DeliveryObservedAt = &now
	}
	if report.SeenByAny != nil && (prior.SeenByAny == nil || *report.SeenByAny != *prior.SeenByAny) {
		next.SeenByAny = report.SeenByAny
		next.SeenObservedAt = &now
	}
	if *next == prior {
		return metadata, false, nil
	}
	updated, err := json.Marshal(fields, json.Deterministic(true))
	return string(updated), err == nil, err
}

// MergeBeeperStatusContext updates a preloaded outgoing Beeper record in place
// after commit. Receipt-only writes cannot affect meeting or calendar projections.
func (s *Store) MergeBeeperStatusContext(ctx context.Context, row *MessageMetadataRecord, report BeeperStatus, now time.Time) (bool, error) {
	updated, changed, err := mergeBeeperStatus(row.Metadata.String, report, now)
	if err != nil || !changed {
		return false, err
	}
	err = s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.lockMeetingEvidenceWith(ctx, tx, row.ID); err != nil {
			return err
		}
		q := boundQuerier{ctx: ctx, q: tx}
		if err := s.requireSyncMessageSourceTx(q, row.ID); err != nil {
			return err
		}
		// The preload precedes the lock. Never replace intervening metadata edits.
		bind := s.dialect.JSONBindExpr()
		guard := `id = ? AND message_type = 'beeper'
			  AND source_id IN (SELECT id FROM sources WHERE source_type = 'beeper')
			  AND metadata IS NOT DISTINCT FROM ` + bind
		result, err := q.Exec(`UPDATE messages SET metadata = `+bind+`
			WHERE `+guard+` AND source_is_from_me = TRUE`, updated, row.ID, row.Metadata)
		if err != nil {
			return fmt.Errorf("update Beeper status for message %d: %w", row.ID, err)
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			// A probe can see a sender correction before ordinary sync archives it.
			// Skip only if attribution alone prevented the write.
			var unverified bool
			if err := q.QueryRow(`SELECT EXISTS (SELECT 1 FROM messages
				WHERE `+guard+` AND source_is_from_me IS NOT TRUE)`, row.ID, row.Metadata).Scan(&unverified); err != nil {
				return fmt.Errorf("check Beeper sender for message %d: %w", row.ID, err)
			}
			if unverified {
				changed = false
				return nil
			}
		}
		if n != 1 {
			return fmt.Errorf("status conflict for Beeper message %d: stale metadata or ineligible row", row.ID)
		}
		return nil
	})
	if err != nil || !changed {
		return false, err
	}
	row.Metadata = sql.NullString{String: updated, Valid: true}
	return true, nil
}

// HasOutgoingBeeperMessages reports whether this source sent a message in the conversation.
func (s *Store) HasOutgoingBeeperMessages(ctx context.Context, sourceID, conversationID int64) (bool, error) {
	var exists bool
	err := s.db.QueryRowContext(ctx, s.Rebind(`SELECT EXISTS (SELECT 1 FROM messages
		WHERE source_id = ? AND conversation_id = ? AND message_type = 'beeper'
		AND source_is_from_me = TRUE)`), sourceID, conversationID).Scan(&exists)
	return exists, err
}
