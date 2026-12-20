package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

type DocbankSender struct {
	AttachmentID, MessageID, NodeID int64
	MessageRef, VersionID, BlobHash string
	Kind, Value, SentAt             string
	Fingerprint                     sql.NullString
}

// DocbankSenderPage bounds work by attachment IDs even when few have receipts.
// A lone From participant can fill a missing sender_id. Prefer the matching
// envelope address over a participant's current email after a merge.
func (s *Store) DocbankSenderPage(ctx context.Context, destination string, after, high int64) ([]DocbankSender, error) {
	var page []DocbankSender
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		rows, err := tx.QueryContext(ctx, `
		SELECT a.id, m.id, COALESCE(d.node_id, 0), COALESCE(d.version_id, ''), COALESCE(d.content_hash, ''),
		       COALESCE(ref.message_ref, ''), claim.fingerprint,
		       m.sent_at, COALESCE(p.vcard_uid, ''),
		       COALESCE((SELECT MIN(`+senderRecipientAddress+`)
		                 FROM message_recipients mr WHERE mr.message_id=m.id
		                   AND mr.participant_id=u.id AND LOWER(mr.recipient_type)='from'
		                   AND TRIM(mr.email_address) <> ''
		                 HAVING COUNT(*)=1), u.email_address, ''), COALESCE(u.phone_number, ''),
		       COALESCE((SELECT i.identifier_type || '/' || i.identifier_value
		                 FROM participant_identifiers i
		                 WHERE i.participant_id = u.id AND i.identifier_value <> '' AND i.identifier_type <> ''
		                 ORDER BY i.is_primary DESC, i.id LIMIT 1), '')
		FROM (
			SELECT id, message_id, content_hash, storage_path, attachment_state, source_attachment_id
			FROM attachments WHERE id > ? AND id <= ? ORDER BY id LIMIT ?
		) a
		JOIN messages m ON m.id = a.message_id
		JOIN sources src ON src.id = m.source_id
		LEFT JOIN docbank_attachment_deliveries d ON d.destination_key = ? AND d.state = 'delivered'
		  AND d.content_hash = `+docbankAttachmentHashSQL+` AND `+docbankAttachmentEligibleWhere()+`
		LEFT JOIN docbank_message_refs ref ON ref.message_id = m.id
		LEFT JOIN docbank_sender_claims claim ON claim.message_ref = ref.message_ref
		  AND claim.destination_key = d.destination_key AND claim.version_id = d.version_id
		LEFT JOIN participants u ON d.node_id > 0 AND NOT `+s.activityUnsentSQL()+`
		  AND u.id = COALESCE(m.sender_id, (
		    SELECT MIN(mr.participant_id) FROM message_recipients mr
		    WHERE mr.message_id = m.id AND LOWER(mr.recipient_type) = 'from'
		    HAVING MIN(mr.participant_id) = MAX(mr.participant_id)))
		LEFT JOIN person_participants pp ON pp.participant_id = u.id
		LEFT JOIN persons p ON p.id = pp.person_id
		ORDER BY a.id`, after, high, s.docbankAttachmentPageLimit(), destination)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var r DocbankSender
			var sent sql.NullTime
			var uid, email, phone, handle string
			if err := rows.Scan(&r.AttachmentID, &r.MessageID, &r.NodeID, &r.VersionID, &r.BlobHash, &r.MessageRef, &r.Fingerprint,
				&sent, &uid, &email, &phone, &handle); err != nil {
				return err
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
		if err := rows.Err(); err != nil {
			return err
		}
		// Allocate once per message, including across page boundaries. A purge
		// cascades through both tables, so a reused row ID starts fresh.
		for i := range page {
			r := &page[i]
			if r.MessageRef != "" || r.Kind == "withdrawn" {
				continue
			}
			var key [32]byte
			if _, err := rand.Read(key[:]); err != nil {
				return fmt.Errorf("generate Docbank message reference: %w", err)
			}
			if err := tx.QueryRowContext(ctx, `
				INSERT INTO docbank_message_refs (message_id, message_ref) VALUES (?, ?)
				ON CONFLICT (message_id) DO UPDATE SET message_ref = docbank_message_refs.message_ref
				RETURNING message_ref`, r.MessageID, hex.EncodeToString(key[:])).Scan(&r.MessageRef); err != nil {
				return err
			}
		}
		return nil
	})
	return page, err
}

// RecordDocbankSender saves an empty fingerprint before writing so a lost
// response cannot hide an update or suppress a subsequent withdrawal.
func (s *Store) RecordDocbankSender(ctx context.Context, destination string, r DocbankSender, fingerprint string) error {
	_, err := s.db.ExecContext(ctx, s.Rebind(`
		INSERT INTO docbank_sender_claims (message_ref, destination_key, version_id, fingerprint)
		VALUES (?, ?, ?, ?) ON CONFLICT (message_ref, destination_key, version_id)
		DO UPDATE SET fingerprint = excluded.fingerprint`), r.MessageRef, destination, r.VersionID, fingerprint)
	return err
}
