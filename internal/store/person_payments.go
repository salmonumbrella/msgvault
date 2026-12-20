package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strings"
	"time"
)

var (
	ErrPaymentInput    = errors.New("invalid payment instructions or missing source evidence")
	ErrPaymentConflict = errors.New("payment version is not current for this person or method")
)

type PaymentWire struct {
	Account          string `json:"account,omitempty"`
	IBAN             string `json:"iban,omitempty"`
	Beneficiary      string `json:"beneficiary,omitempty"`
	BankName         string `json:"bank_name,omitempty"`
	BankAddress      string `json:"bank_address,omitempty"`
	SWIFTBIC         string `json:"swift_bic,omitempty"`
	Routing          string `json:"routing,omitempty"`
	Transit          string `json:"transit,omitempty"`
	Institution      string `json:"institution,omitempty"`
	IntermediaryBank string `json:"intermediary_bank,omitempty"`
	Currency         string `json:"currency,omitempty"`
	Reference        string `json:"reference,omitempty"`
}

type PaymentInstructions struct {
	Method string       `json:"method"`
	Handle string       `json:"handle,omitempty"`
	Wire   *PaymentWire `json:"wire,omitzero" nullable:"false"`
	Note   string       `json:"note,omitempty"`
}

type PersonPaymentInput struct {
	Instructions PaymentInstructions `json:"instructions"`
	MessageID    int64               `json:"message_id"`
	AttachmentID *int64              `json:"attachment_id,omitzero" nullable:"false"`
	ValidFrom    *time.Time          `json:"valid_from,omitzero" nullable:"false"`
}

type PersonPaymentVersion struct {
	ID               int64               `json:"id"`
	Instructions     PaymentInstructions `json:"instructions"`
	MessageID        int64               `json:"message_id"`
	AttachmentID     *int64              `json:"attachment_id,omitzero" nullable:"false"`
	SourceType       string              `json:"source_type"`
	SourceIdentifier string              `json:"source_identifier"`
	SourceMessageID  *string             `json:"source_message_id,omitzero" nullable:"false"`
	SourcePartKey    *string             `json:"source_part_key,omitzero" nullable:"false"`
	AttachmentHash   *string             `json:"attachment_hash,omitzero" nullable:"false"`
	EvidenceStatus   string              `json:"evidence_status" doc:"Original evidence metadata is available, changed, unavailable or unverified (hashless attachment)."`
	SenderID         *int64              `json:"sender_id,omitzero" nullable:"false"`
	Sender           string              `json:"sender"`
	SenderBound      bool                `json:"sender_bound"`
	SentAt           time.Time           `json:"sent_at"`
	ValidFrom        time.Time           `json:"valid_from"`
	RetiredAt        *time.Time          `json:"retired_at,omitzero" nullable:"false"`
	SupersededBy     *int64              `json:"superseded_by,omitzero" nullable:"false"`
}

func (p PaymentInstructions) valid() bool {
	switch p.Method {
	case "zelle", "interac", "cash_app", "venmo", "paypal", "wise", "other":
		return strings.TrimSpace(p.Handle) != "" && p.Wire == nil
	case "wire":
		return p.Handle == "" && p.Wire != nil && (strings.TrimSpace(p.Wire.Account) != "" || strings.TrimSpace(p.Wire.IBAN) != "")
	}
	return false
}

// Lock the same row as permanent deletion before resolving UID ownership.
func (s *Store) paymentOwnerTx(ctx context.Context, tx *loggedTx, personID int64) (string, error) {
	var uid string
	err := tx.QueryRowContext(ctx, `SELECT vcard_uid FROM persons WHERE id = ?`+s.dialect.SelectForUpdate(), personID).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrPersonNotFound
	}
	return uid, err
}

// WritePersonPayment adds an independent version (previousID zero), replaces
// an active version, or retires it without a successor (nil input).
func (s *Store) WritePersonPayment(ctx context.Context, personID, previousID int64, input *PersonPaymentInput) (int64, error) {
	if previousID < 0 || (previousID == 0 && input == nil) {
		return 0, ErrPaymentInput
	}
	if input != nil && (!input.Instructions.valid() || input.MessageID <= 0 ||
		(input.AttachmentID != nil && *input.AttachmentID <= 0)) {
		return 0, ErrPaymentInput
	}
	var id int64
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		uid, err := s.paymentOwnerTx(ctx, tx, personID)
		if err != nil {
			return err
		}
		if previousID != 0 {
			// Carry the chain's UID through a merge so reversal restores the entire chain.
			var payload string
			err = tx.QueryRowContext(ctx, `SELECT person_uid, instructions FROM person_payment_versions
				WHERE id = ? AND retired_at IS NULL AND person_uid IN (`+personUIDsSQL+`)`, previousID, personID, personID).Scan(&uid, &payload)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrPaymentConflict
			}
			if err != nil {
				return err
			}
			if input != nil {
				var previous PaymentInstructions
				if err := json.Unmarshal([]byte(payload), &previous); err != nil {
					return err
				}
				if previous.Method != input.Instructions.Method {
					return ErrPaymentConflict
				}
			}
		}
		if input != nil {
			id, err = insertPersonPaymentTx(ctx, tx, uid, input)
			if err != nil {
				return err
			}
		}
		// Permanent deletion discards payment history. Invalidate its CAS
		// token without changing the card or freezing remote-owned fields.
		if err := s.advanceCardDAVAutomaticBindingBaselineTx(ctx, tx, personID); err != nil {
			return err
		}
		if err := s.bumpPersonRecordRevisionsTx(ctx, tx, personID); err != nil {
			return err
		}
		if previousID == 0 {
			return nil
		}
		result, err := tx.ExecContext(ctx, `UPDATE person_payment_versions SET retired_at = CURRENT_TIMESTAMP, superseded_by = ?
			WHERE id = ? AND retired_at IS NULL`, nullIfZero(id), previousID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrPaymentConflict
		}
		if input == nil {
			id = previousID
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func insertPersonPaymentTx(ctx context.Context, tx *loggedTx, uid string, input *PersonPaymentInput) (int64, error) {
	var evidence PersonPaymentVersion
	err := tx.QueryRowContext(ctx, `SELECT p.id,
		COALESCE(NULLIF(TRIM(p.email_address), ''), NULLIF(TRIM(p.phone_number), ''),
			NULLIF(TRIM(p.display_name), ''), (
				SELECT pi.identifier_value FROM participant_identifiers pi
				WHERE pi.participant_id = p.id AND TRIM(pi.identifier_value) <> ''
				ORDER BY CASE WHEN pi.is_primary THEN 0 ELSE 1 END, pi.id LIMIT 1
			), ''), m.sent_at,
		src.source_type, src.identifier, m.source_message_id, a.source_part_key, a.content_hash
		FROM messages m JOIN participants p ON p.id = m.sender_id
		JOIN sources src ON src.id = m.source_id
		LEFT JOIN attachments a ON a.id = ? AND a.message_id = m.id
		WHERE m.id = ? AND m.sent_at IS NOT NULL AND (? = FALSE OR a.id IS NOT NULL)`,
		input.AttachmentID, input.MessageID, input.AttachmentID != nil).Scan(
		&evidence.SenderID, &evidence.Sender, &evidence.SentAt, &evidence.SourceType,
		&evidence.SourceIdentifier, &evidence.SourceMessageID, &evidence.SourcePartKey, &evidence.AttachmentHash)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrPaymentInput
	}
	if err != nil {
		return 0, err
	}
	if strings.TrimSpace(evidence.Sender) == "" || evidence.SentAt.IsZero() {
		return 0, ErrPaymentInput
	}
	sentAt := evidence.SentAt.UTC()
	validFrom := sentAt
	if input.ValidFrom != nil {
		validFrom = input.ValidFrom.UTC()
	}
	// A valid RFC 3339 offset can move the UTC instant outside the four-digit
	// year range and make the entire history impossible to encode.
	if sentAt.Year() < 0 || sentAt.Year() > 9999 || validFrom.Year() < 0 || validFrom.Year() > 9999 {
		return 0, ErrPaymentInput
	}
	payload, err := json.Marshal(input.Instructions)
	if err != nil {
		return 0, err
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO person_payment_versions
		(person_uid, instructions, message_id, attachment_id, live_message_id, live_attachment_id,
		source_type, source_identifier, source_message_id, source_part_key, attachment_hash,
		sender_id, sender, sent_at, valid_from)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		uid, string(payload), input.MessageID, input.AttachmentID, input.MessageID, input.AttachmentID,
		evidence.SourceType, evidence.SourceIdentifier, evidence.SourceMessageID, evidence.SourcePartKey,
		evidence.AttachmentHash, evidence.SenderID, evidence.Sender, sentAt, validFrom).Scan(&id)
	return id, err
}

// ListPersonPayments releases no instructions until the receipt commits.
func (s *Store) ListPersonPayments(ctx context.Context, personID int64) ([]PersonPaymentVersion, error) {
	versions := []PersonPaymentVersion{}
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		uid, err := s.paymentOwnerTx(ctx, tx, personID)
		if err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT v.id, v.instructions, v.message_id, v.attachment_id,
			v.source_type, v.source_identifier, v.source_message_id, v.source_part_key, v.attachment_hash,
			v.sender_id, v.sender, v.sent_at, v.valid_from, v.retired_at, v.superseded_by,
			EXISTS (SELECT 1 FROM person_participants pp WHERE pp.person_id = ? AND pp.participant_id = v.sender_id) AS sender_bound,
			CASE
				WHEN m.id IS NULL OR (v.attachment_id IS NOT NULL AND a.id IS NULL) THEN 'unavailable'
				WHEN src.source_type <> v.source_type OR src.identifier <> v.source_identifier
					OR m.source_message_id IS DISTINCT FROM v.source_message_id
					OR m.sender_id IS DISTINCT FROM v.sender_id
					OR a.source_part_key IS DISTINCT FROM v.source_part_key
					OR a.content_hash IS DISTINCT FROM v.attachment_hash THEN 'changed'
				WHEN v.attachment_id IS NOT NULL AND COALESCE(v.attachment_hash, '') = '' THEN 'unverified'
				ELSE 'available'
			END, m.sent_at
			FROM person_payment_versions v
			LEFT JOIN messages m ON m.id = v.live_message_id
			LEFT JOIN sources src ON src.id = m.source_id
			LEFT JOIN attachments a ON a.id = v.live_attachment_id AND a.message_id = m.id
			WHERE v.person_uid IN (`+personUIDsSQL+`)
			ORDER BY (v.retired_at IS NULL) DESC, sender_bound DESC, v.valid_from DESC, v.id DESC`, personID, personID, personID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var v PersonPaymentVersion
			var liveSentAt sql.NullTime
			var payload string
			if err := rows.Scan(&v.ID, &payload, &v.MessageID, &v.AttachmentID,
				&v.SourceType, &v.SourceIdentifier, &v.SourceMessageID, &v.SourcePartKey, &v.AttachmentHash,
				&v.SenderID, &v.Sender, &v.SentAt, &v.ValidFrom,
				&v.RetiredAt, &v.SupersededBy, &v.SenderBound, &v.EvidenceStatus, &liveSentAt); err != nil {
				return err
			}
			// SQLite can store the same instant with different offsets or precision.
			if v.EvidenceStatus != "unavailable" && (!liveSentAt.Valid || !liveSentAt.Time.Equal(v.SentAt)) {
				v.EvidenceStatus = "changed"
			}
			if err := json.Unmarshal([]byte(payload), &v.Instructions); err != nil {
				return err
			}
			versions = append(versions, v)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO person_payment_reads (person_uid,actor,version_count) VALUES (?,'owner',?)`, uid, len(versions))
		return err
	})
	if err != nil {
		return nil, err
	}
	return versions, nil
}
