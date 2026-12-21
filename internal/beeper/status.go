package beeper

import (
	"context"
	"database/sql"
	"encoding/json/jsontext"
	"encoding/json/v2"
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
	row, ok := existing[m.ID]
	if !ok || !persistsMessageRow(m) {
		return nil
	}
	_, err := imp.refreshKnownStatus(ctx, cc, m, existing, row.ID, sum)
	return err
}

func (imp *Importer) refreshKnownStatus(ctx context.Context, cc *chatScope, m *Message, existing map[string]store.MessageMetadataRecord, messageID int64, sum *ImportSummary) (bool, error) {
	changed, err := imp.refreshStatus(ctx, cc, existing, m, messageID)
	if changed {
		sum.MessagesProcessed++
		sum.MessagesUpdated++
	}
	return changed, err
}

func (imp *Importer) refreshStatus(ctx context.Context, cc *chatScope, existing map[string]store.MessageMetadataRecord, m *Message, messageID int64) (bool, error) {
	report := cc.reportedStatus(m)
	if report == (store.BeeperStatus{}) {
		return false, nil
	}
	row := existing[m.ID]
	// Reconnected rows missed the preload. Keep the ID mismatch until
	// a report needs the archived metadata, even across repeated IDs.
	if row.ID != messageID {
		metadata, err := imp.store.GetMessageMetadataContext(ctx, messageID)
		if err != nil {
			return false, err
		}
		row = store.MessageMetadataRecord{ID: messageID, Metadata: metadata}
		existing[m.ID] = row
	}
	updated, changed, err := store.MergeBeeperStatus(row.Metadata.String, report, time.Now().UTC())
	if err != nil || !changed {
		return false, err
	}
	row.Metadata = sql.NullString{String: updated, Valid: true}
	if err := imp.store.SetMessageMetadataContext(ctx, row.ID, row.Metadata); err != nil {
		return false, err
	}
	// A repeated ID on this page must merge against the latest write.
	existing[m.ID] = row
	return true, nil
}
