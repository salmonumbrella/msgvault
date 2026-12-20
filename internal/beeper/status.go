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

// Load metadata alongside the IDs needed by the page walk. Consume each
// record once so repeated IDs cannot merge against a stale observation.
func (imp *Importer) statusPage(ctx context.Context, cc *chatScope, ids []string) (map[string]int64, error) {
	records, err := imp.store.MessageMetadataBatch(ctx, cc.sourceID, ids)
	if err != nil {
		return nil, err
	}
	cc.statusRecords = records
	existing := make(map[string]int64, len(records))
	for key, row := range records {
		existing[key] = row.ID
	}
	return existing, nil
}

// Receipts can change without advancing chat activity. Incoming-only chats
// need no extra request after the daily history probe.
func (imp *Importer) refreshQuietReceipts(ctx context.Context, cc *chatScope, cutoff time.Time, sum *ImportSummary) error {
	outgoing, err := imp.store.HasOutgoingBeeperMessages(ctx, cc.sourceID, cc.convID)
	if err != nil || !outgoing {
		return err
	}
	if cc.opts.stopRequested() {
		sum.Stopped = true
		return nil
	}
	return imp.reconcileChat(ctx, cc, cutoff, true, sum)
}

func (imp *Importer) refreshPageStatus(ctx context.Context, cc *chatScope, items []Message, existing map[string]int64, sum *ImportSummary) error {
	for i := range items {
		m := &items[i]
		if id, ok := existing[m.ID]; ok {
			changed, err := imp.refreshStatus(ctx, cc, id, m)
			if err != nil {
				return err
			}
			if changed {
				sum.MessagesUpdated++
			}
		}
	}
	return nil
}

func (imp *Importer) refreshStatus(ctx context.Context, cc *chatScope, id int64, m *Message) (bool, error) {
	if !messageBelongsToAccount(true, cc.opts.AccountID, m) || !persistsMessageRow(m) {
		return false, nil
	}
	report := reportedStatus(m)
	if report == (store.BeeperStatus{}) {
		return false, nil
	}
	row, ok := cc.statusRecords[m.ID]
	delete(cc.statusRecords, m.ID)
	metadata := row.Metadata
	if !ok || row.ID != id {
		var err error
		metadata, err = imp.store.GetMessageMetadataContext(ctx, id)
		if err != nil {
			return false, err
		}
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
	err = imp.store.SetMessageMetadataContext(ctx, id, sql.NullString{String: string(updated), Valid: true})
	return err == nil, err
}
