package store

import (
	"encoding/json/v2"
	"time"
)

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
	var fields struct {
		Status BeeperStatus `json:"beeper_status"`
	}
	if metadata == "" || json.Unmarshal([]byte(metadata), &fields) != nil {
		return nil
	}
	s := fields.Status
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
	if s == (BeeperStatus{}) {
		return nil
	}
	return &s
}
