package beeper

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

// An opaque nonblank string is evidence only. Never interpret it as a
// participant or an instant, including inside a group receipt.
func seenScalar(v jsontext.Value) *bool {
	switch v.Kind() {
	case 't', 'f':
		return new(v.Kind() == 't')
	case '"':
		var s string
		if json.Unmarshal(v, &s) == nil && strings.TrimSpace(s) != "" {
			return new(true)
		}
	}
	return nil
}

func seenByAny(v jsontext.Value) *bool {
	if v.Kind() != '{' {
		return seenScalar(v)
	}
	var group map[string]jsontext.Value
	if json.Unmarshal(v, &group) != nil || len(group) == 0 {
		return nil
	}
	allFalse := true
	for _, member := range group {
		seen := seenScalar(member)
		if seen == nil {
			allFalse = false
		} else if *seen {
			return seen
		}
	}
	if allFalse {
		return new(false)
	}
	return nil
}

func reportedStatus(m *Message) store.BeeperStatus {
	var result store.BeeperStatus
	if !m.IsSender {
		return result
	}
	result.SeenByAny = seenByAny(m.Seen)
	var send struct {
		Status    jsontext.Value `json:"status"`
		Delivered jsontext.Value `json:"deliveredToUsers"`
	}
	if m.SendStatus.Kind() != '{' || json.Unmarshal(m.SendStatus, &send) != nil {
		return result
	}
	var status string
	if json.Unmarshal(send.Status, &status) == nil && store.ValidBeeperSendStatus(status) {
		result.SendStatus = status
	}
	var users []string
	if json.Unmarshal(send.Delivered, &users) == nil && len(users) > 0 {
		for _, user := range users {
			if strings.TrimSpace(user) == "" {
				return result
			}
		}
		result.DeliveredToAny = true
	}
	return result
}

func (imp *Importer) refreshStatus(ctx context.Context, accountID string, id int64, m *Message) error {
	if account := strings.TrimSpace(m.AccountID); account != "" && account != strings.TrimSpace(accountID) {
		return nil
	}
	report := reportedStatus(m)
	if report == (store.BeeperStatus{}) {
		return nil
	}
	metadata, err := imp.store.GetMessageMetadataContext(ctx, id)
	if err != nil {
		return err
	}
	prior := store.ParseBeeperStatus(metadata.String)
	if prior == nil {
		prior = &store.BeeperStatus{}
	}
	next := *prior
	now := time.Now().UTC()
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
	if next == *prior {
		return nil
	}
	fields := make(map[string]jsontext.Value)
	if metadata.Valid && metadata.String != "" {
		if err := json.Unmarshal([]byte(metadata.String), &fields); err != nil {
			return fmt.Errorf("decode Beeper metadata: %w", err)
		}
	}
	if fields == nil {
		fields = make(map[string]jsontext.Value)
	}
	fields["beeper_status"], err = json.Marshal(next)
	if err != nil {
		return err
	}
	updated, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return err
	}
	return imp.store.SetMessageMetadataContext(ctx, id, sql.NullString{String: string(updated), Valid: true})
}
