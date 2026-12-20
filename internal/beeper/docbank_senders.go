package beeper

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"go.kenn.io/msgvault/internal/docbankmedia"
	"go.kenn.io/msgvault/internal/store"
)

// syncSenders freezes the high water so continuous imports cannot starve
// corrections to old messages. Only request continuations within a rotation.
func (w *AttachmentMirror) syncSenders(ctx context.Context, deadline time.Time) (bool, error) {
	if !time.Now().Before(deadline) {
		return false, nil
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
		if time.Now().Before(before.NextFullScanAt) {
			return nil
		}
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
	if err != nil || after.PassHighWater == 0 {
		return false, err
	}
	sendCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var failure error
	seen := make(map[docbankmedia.SenderOccurrence]bool)
	for _, r := range page {
		if sendCtx.Err() != nil {
			break
		}
		occurrence := docbankmedia.SenderOccurrence{NodeID: r.NodeID, VersionID: r.VersionID, BlobHash: r.BlobHash,
			ArchiveID: archive, MessageRef: r.MessageRef}
		if !seen[occurrence] {
			seen[occurrence] = true
			if err := w.syncSender(sendCtx, occurrence, r); err != nil {
				failure = fmt.Errorf("sync attachment sender: %w", err)
				// Older servers lack the entire route. Resume here after an
				// upgrade, but let a missing upload yield to other versions.
				if e, ok := errors.AsType[*docbankmedia.HTTPError](err); ok && e.Status == http.StatusNotFound && e.Reason == "" {
					failure = fmt.Errorf("configured Docbank server does not support msgvault-sender/v1: %w", err)
				} else if sendCtx.Err() == nil && !errors.Is(err, errBeeperMediaGateBusy) {
					// Retry a failed occurrence next rotation. A local cutoff
					// instead resumes the unfinished request next pass.
					after.AfterAttachmentID = r.AttachmentID
				}
				break
			}
		}
		after.AfterAttachmentID = r.AttachmentID
	}
	if len(page) == 0 || after.AfterAttachmentID >= after.PassHighWater {
		after.AfterAttachmentID, after.PassHighWater = 0, 0
		after.NextFullScanAt = time.Now().UTC().Add(time.Minute)
	}
	if before == after {
		return false, failure
	}
	var swapped bool
	err = w.gated(ctx, func() (err error) {
		swapped, err = w.store.AdvanceDocbankAttachmentScan(ctx, key, before, after)
		return err
	})
	advanced := swapped && after.AfterAttachmentID > before.AfterAttachmentID
	return advanced && failure == nil && err == nil, errors.Join(failure, err)
}

func (w *AttachmentMirror) syncSender(ctx context.Context, occurrence docbankmedia.SenderOccurrence, r store.DocbankSender) error {
	// Never create tombstones for drafts or unknown senders we haven't tried to send.
	if r.NodeID <= 0 || r.Kind == "withdrawn" && !r.Fingerprint.Valid {
		return nil
	}
	fingerprint := hashDelimited(r.Kind, r.Value, r.SentAt)
	if r.Fingerprint.String == fingerprint {
		return nil
	}
	save := func(value string) error {
		return w.gated(ctx, func() error {
			return w.store.RecordDocbankSender(ctx, w.destination, r, value)
		})
	}
	sender := docbankmedia.AttachmentSender{Kind: r.Kind, Value: r.Value, SentAt: r.SentAt}
	if err := w.client.SyncSender(ctx, occurrence, sender, func() error { return save("") }); err != nil {
		return err
	}
	return save(fingerprint)
}
