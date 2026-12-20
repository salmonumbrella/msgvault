package beeper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
)

// syncSenders rotates one bounded page per scheduled pass independently of
// upload discovery. Freeze the high water so new imports cannot starve edits
// to old senders. Failed claims get another turn on the next rotation.
func (w *AttachmentMirror) syncSenders(ctx context.Context, deadline time.Time) error {
	if !time.Now().Before(deadline) {
		return nil
	}
	key := "docbank-senders:" + w.destination
	var before, after store.BeeperMediaScan
	var archive string
	var page []store.DocbankSender
	err := w.gated(ctx, func() (err error) {
		before, err = w.store.LoadDocbankAttachmentScan(ctx, key)
		if err != nil {
			return err
		}
		after = before
		if after.PassHighWater == 0 {
			after.PassHighWater, err = w.store.BeeperMediaAttachmentHighWater(ctx)
			if err != nil || after.PassHighWater == 0 {
				return err
			}
		}
		archive, err = w.store.ArchiveUIDContext(ctx)
		if err != nil {
			return err
		}
		page, err = w.store.DocbankSenderPage(ctx, w.destination, after.AfterAttachmentID, after.PassHighWater)
		return err
	})
	if err != nil {
		return err
	}
	sendCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var failure error
	seen := make(map[docbankmedia.SenderOccurrence]bool)
	for _, r := range page {
		if sendCtx.Err() != nil {
			break
		}
		after.AfterAttachmentID = r.AttachmentID
		if r.NodeID <= 0 {
			continue
		}
		occurrence := docbankmedia.SenderOccurrence{NodeID: r.NodeID, VersionID: r.VersionID, BlobHash: r.BlobHash, ArchiveID: archive,
			MessageRef: hashDelimited(archive, strconv.FormatInt(r.MessageID, 10))}
		if seen[occurrence] {
			continue
		}
		seen[occurrence] = true
		err := w.client.SyncSender(sendCtx, occurrence, docbankmedia.AttachmentSender{Kind: r.Kind, Value: r.Value, SentAt: r.SentAt})
		if err != nil {
			// Older Docbank installations have no sender route. Leave file
			// delivery intact and try another occurrence on the next tick.
			if e, ok := errors.AsType[*docbankmedia.HTTPError](err); !ok || e.Status != http.StatusNotFound {
				failure = fmt.Errorf("sync attachment sender: %w", err)
			}
			break
		}
	}
	if len(page) == 0 || after.AfterAttachmentID >= after.PassHighWater {
		after.AfterAttachmentID, after.PassHighWater = 0, 0
	}
	if before == after {
		return failure
	}
	err = w.gated(ctx, func() error {
		_, err := w.store.AdvanceDocbankAttachmentScan(ctx, key, before, after)
		return err
	})
	return errors.Join(failure, err)
}
