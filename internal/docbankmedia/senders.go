package docbankmedia

import (
	"context"
	"net/http"
)

type SenderOccurrence struct {
	NodeID     int64  `json:"node_id"`
	VersionID  string `json:"content_version_id"`
	BlobHash   string `json:"blob_hash"`
	ArchiveID  string `json:"archive_id"`
	MessageRef string `json:"message_ref"`
}

type AttachmentSender struct {
	Kind   string `json:"kind"`
	Value  string `json:"value"`
	SentAt string `json:"sent_at,omitempty"`
}

// SyncSender verifies the exact upload and protocol before disclosing sender
// details. After a valid probe, beforeWrite can persist the attempt before
// the claim goes on the wire. A failed write needs a fresh probe next pass.
func (c *Client) SyncSender(ctx context.Context, occurrence SenderOccurrence, sender AttachmentSender, beforeWrite func() error) error {
	type claim struct {
		AttachmentSender

		Revision int64 `json:"revision"`
	}
	request := struct {
		SenderOccurrence

		Sender *claim `json:"sender,omitempty"`
	}{SenderOccurrence: occurrence}
	post := func() (int64, error) {
		var receipt struct {
			Protocol   string `json:"protocol"`
			VersionID  string `json:"content_version_id"`
			MessageRef string `json:"message_ref"`
			Revision   *int64 `json:"revision"`
		}
		if err := c.jsonRequest(ctx, http.MethodPost, "/api/v1/people/msgvault-sender", request, &receipt); err != nil {
			return 0, err
		}
		if receipt.Protocol != "msgvault-sender/v1" || receipt.VersionID != occurrence.VersionID || receipt.MessageRef != occurrence.MessageRef || receipt.Revision == nil || *receipt.Revision < 0 {
			return 0, ErrInvalidReceipt
		}
		return *receipt.Revision, nil
	}
	rev, err := post()
	if err != nil {
		return err
	}
	if beforeWrite != nil {
		if err := beforeWrite(); err != nil {
			return err
		}
	}
	// Even at revision zero a withdrawal must fence an in-flight insertion.
	request.Sender = &claim{sender, rev}
	got, err := post()
	if err != nil {
		return err
	}
	if got == 0 || got < rev || got-rev > 1 {
		return ErrInvalidReceipt
	}
	return nil
}
