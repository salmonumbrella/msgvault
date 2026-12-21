package beeper

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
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
	if json.Unmarshal(m.SendStatus, &send) != nil {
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
	changed, err := imp.store.MergeBeeperStatusContext(ctx, &row, report, time.Now().UTC())
	if err != nil || !changed {
		return false, err
	}
	// A repeated ID on this page must merge against the latest write.
	existing[m.ID] = row
	return true, nil
}

// nextReceiptCursor wraps at the known oldest message or an exhausted page.
func nextReceiptCursor(page *ListMessagesOutput, readCursor string, cs *ChatState) string {
	if len(page.Items) == 0 || !page.HasMore || page.OldestCursor == "" || page.OldestCursor == readCursor || page.OldestCursor == cs.Oldest {
		return ""
	}
	return page.OldestCursor
}

func (imp *Importer) refreshReceipts(ctx context.Context, cc *chatScope, sum *ImportSummary) (bool, error) {
	cs := cc.cs
	if cc.opts.Limit != 0 || !cc.tailScan || !cs.Done {
		return true, nil
	}
	outgoing, err := imp.store.HasOutgoingBeeperMessages(ctx, cc.sourceID, cc.convID)
	if err != nil || !outgoing {
		return err == nil, err
	}
	cycle := cc.state.TailScanStarted
	read := func(cursor string) (*ListMessagesOutput, bool, error) {
		page, err := imp.listMessagesPage(ctx, cc.opts, cc.chatID, cursor, "before")
		if errors.Is(err, errBeeperBudgetExpired) {
			sum.Stopped = true
			return nil, false, nil
		}
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if err != nil {
			if cursor != "" && errors.Is(err, ErrNotFound) {
				cs.ReceiptCursor, cs.ReceiptHead = "", ""
				imp.recordItem(cc.syncID, cc.chatID, "fetch", store.SyncRunItemStatusSkipped, "beeper_receipt_cursor_rejected", err)
				return nil, false, nil
			}
			if cursor != "" && !errors.Is(err, ErrUnauthorized) {
				imp.recordItem(cc.syncID, cc.chatID, "fetch", store.SyncRunItemStatusSkipped, "beeper_receipt_cursor_unavailable", err)
				return nil, true, nil
			}
			return nil, false, imp.recordChatFetchError(ctx, cc, sum, err)
		}
		ids := make([]string, 0, len(page.Items))
		for i := range page.Items {
			m := &page.Items[i]
			if cc.ownsMessage(m) && persistsMessageRow(m) {
				ids = append(ids, m.ID)
			}
		}
		existing, err := imp.store.MessageMetadataBatch(ctx, cc.sourceID, ids)
		if err != nil {
			return nil, false, err
		}
		for i := range page.Items {
			m := &page.Items[i]
			if cc.ownsMessage(m) {
				if err := imp.refreshArchivedStatus(ctx, cc, m, existing, sum); err != nil {
					return nil, false, err
				}
			}
		}
		return page, true, nil
	}
	if cs.ReceiptHead != cycle {
		page, complete, err := read("")
		if !complete || err != nil {
			return false, err
		}
		cs.ReceiptHead = cycle
		if cs.ReceiptCursor == "" {
			cs.ReceiptCursor = nextReceiptCursor(page, "", cs)
		}
	}
	if cs.ReceiptCursor != "" {
		if cc.opts.stopRequested() {
			sum.Stopped = true
			return false, nil
		}
		cursor := cs.ReceiptCursor
		page, complete, err := read(cursor)
		if !complete || err != nil {
			return false, err
		}
		if page == nil {
			return true, nil
		}
		cs.ReceiptCursor = nextReceiptCursor(page, cursor, cs)
	}
	return true, nil
}
