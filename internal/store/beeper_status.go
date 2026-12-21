package store

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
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

// MergeBeeperStatus timestamps changed signals independently. An absent
// report leaves the last observation intact. Opaque records stay untouched.
func MergeBeeperStatus(metadata string, report BeeperStatus, now time.Time) (string, bool, error) {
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
