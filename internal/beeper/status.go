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
	kind := v.Kind()
	if kind == 't' || kind == 'f' {
		return new(kind == 't')
	}
	if kind == '"' {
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

func (cc *chatScope) reportedStatus(m *Message) store.BeeperStatus {
	var result store.BeeperStatus
	// Even in non-merged chats, ignore receipts attributed to another account.
	if !m.IsSender || !messageBelongsToAccount(true, cc.opts.AccountID, m) {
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

func (imp *Importer) refreshArchivedStatus(ctx context.Context, cc *chatScope, m *Message, existing map[string]store.MessageMetadataRecord, sum *ImportSummary) error {
	if _, ok := existing[m.ID]; !ok || !persistsMessageRow(m) {
		return nil
	}
	changed, err := imp.refreshStatus(ctx, cc, existing, m)
	if changed {
		sum.MessagesUpdated++
	}
	return err
}

func (imp *Importer) refreshStatus(ctx context.Context, cc *chatScope, existing map[string]store.MessageMetadataRecord, m *Message) (bool, error) {
	report := cc.reportedStatus(m)
	if report == (store.BeeperStatus{}) {
		return false, nil
	}
	row := existing[m.ID]
	metadata := row.Metadata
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
		return false, nil
	}
	// Keep extensions from newer writers at both levels. Only known fields
	// are projected on reads.
	var fields map[string]jsontext.Value
	if metadata.Valid && metadata.String != "" {
		if err := json.Unmarshal([]byte(metadata.String), &fields); err != nil {
			return false, fmt.Errorf("decode Beeper metadata: %w", err)
		}
	}
	if fields == nil {
		fields = make(map[string]jsontext.Value)
	}
	var status map[string]jsontext.Value
	if raw, ok := fields["beeper_status"]; ok {
		if err := json.Unmarshal(raw, &status); err != nil {
			return false, fmt.Errorf("decode Beeper status: %w", err)
		}
	}
	if _, versioned := status["version"]; versioned {
		return false, nil // Only the unversioned format is safe to update.
	}
	encoded, err := json.Marshal(next)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(encoded, &status); err != nil {
		return false, err
	}
	fields["beeper_status"], err = json.Marshal(status, json.Deterministic(true))
	if err != nil {
		return false, err
	}
	updated, err := json.Marshal(fields, json.Deterministic(true))
	if err != nil {
		return false, err
	}
	row.Metadata = sql.NullString{String: string(updated), Valid: true}
	if err := imp.store.SetMessageMetadataContext(ctx, row.ID, row.Metadata); err != nil {
		return false, err
	}
	// A repeated ID on this page must merge against the latest write.
	existing[m.ID] = row
	return true, nil
}
