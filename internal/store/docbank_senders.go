package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

type DocbankSender struct {
	AttachmentID, MessageID, NodeID int64
	VersionID, BlobHash             string
	Kind, Value, SentAt             string
}

// DocbankSenderPage bounds work by attachment IDs even when few have receipts.
// Only the owning message's sender can supply evidence. A missing sender
// withdraws any previous claim without consulting recipients or display names.
func (s *Store) DocbankSenderPage(ctx context.Context, destination string, after, high int64) ([]DocbankSender, error) {
	rows, err := s.db.QueryContext(ctx, s.Rebind(`
		SELECT a.id, m.id, COALESCE(d.node_id, 0), COALESCE(d.version_id, ''), COALESCE(d.content_hash, ''),
		       m.sent_at, COALESCE(p.vcard_uid, ''), COALESCE(u.email_address, ''), COALESCE(u.phone_number, ''),
		       COALESCE((SELECT i.identifier_type || '/' || i.identifier_value
		                 FROM participant_identifiers i
		                 WHERE i.participant_id = u.id AND i.identifier_value <> '' AND i.identifier_type <> ''
		                 ORDER BY i.is_primary DESC, i.id LIMIT 1), '')
		FROM (
			SELECT id, message_id, content_hash, storage_path, attachment_state, source_attachment_id
			FROM attachments WHERE id > ? AND id <= ? ORDER BY id LIMIT ?
		) a
		JOIN messages m ON m.id = a.message_id
		LEFT JOIN docbank_attachment_deliveries d ON d.destination_key = ? AND d.state = 'delivered'
		  AND d.content_hash = LOWER(COALESCE(NULLIF(a.content_hash, ''), SUBSTR(a.storage_path, 4)))
		  AND `+docbankAttachmentEligibleWhere()+`
		LEFT JOIN participants u ON u.id = m.sender_id
		LEFT JOIN person_participants pp ON pp.participant_id = u.id
		LEFT JOIN persons p ON p.id = pp.person_id
		ORDER BY a.id`), after, high, s.docbankAttachmentPageLimit(), destination)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var page []DocbankSender
	for rows.Next() {
		var r DocbankSender
		var sent sql.NullTime
		var uid, email, phone, handle string
		if err := rows.Scan(&r.AttachmentID, &r.MessageID, &r.NodeID, &r.VersionID, &r.BlobHash, &sent, &uid, &email, &phone, &handle); err != nil {
			return nil, err
		}
		email, phone, handle = strings.TrimSpace(email), strings.TrimSpace(phone), strings.TrimSpace(handle)
		switch {
		case uid != "":
			r.Kind, r.Value = "vcard_uid", uid
		case email != "":
			r.Kind, r.Value = "email", email
		case phone != "":
			r.Kind, r.Value = "phone", phone
		case handle != "":
			r.Kind, r.Value = "handle", handle
		default:
			r.Kind = "withdrawn"
		}
		if sent.Valid && !sent.Time.IsZero() && r.Kind != "withdrawn" {
			r.SentAt = sent.Time.UTC().Format(time.RFC3339Nano)
		}
		page = append(page, r)
	}
	return page, rows.Err()
}
