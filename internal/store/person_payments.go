package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Payment errors carry fixed text only, so no caller can echo a value.
var (
	ErrPaymentInput    = errors.New("invalid payment record")
	ErrPaymentConflict = errors.New("payment version is not a current version of this person")

	errStoredPaymentDecode = errors.New("stored payment instructions do not decode")
)

const maxPaymentFieldBytes = 2048

// PaymentWire holds bank transfer details as opaque strings; no checksum is
// computed or required.
type PaymentWire struct {
	Beneficiary      string `json:"beneficiary,omitempty"`
	BankName         string `json:"bank_name,omitempty"`
	BankAddress      string `json:"bank_address,omitempty"`
	Account          string `json:"account,omitempty"`
	IBAN             string `json:"iban,omitempty"`
	SwiftBIC         string `json:"swift_bic,omitempty"`
	Routing          string `json:"routing,omitempty"`
	Transit          string `json:"transit,omitempty"`
	Institution      string `json:"institution,omitempty"`
	IntermediaryBank string `json:"intermediary_bank,omitempty"`
	Currency         string `json:"currency,omitempty"`
	Reference        string `json:"reference,omitempty"`
}

// PaymentInstructions is one way to pay a person.
type PaymentInstructions struct {
	Method string       `json:"method" enum:"zelle,interac,cash_app,venmo,paypal,wise,wire,other"`
	Handle string       `json:"handle,omitempty" doc:"Address, phone, tag, or username; required for every method except wire and other"`
	Wire   *PaymentWire `json:"wire,omitempty" doc:"Required for wire, with account or iban; refused for other methods"`
	Note   string       `json:"note,omitempty"`
}

// PersonPaymentInput cites the archived message the instructions came from;
// ValidFrom defaults to that message's time.
type PersonPaymentInput struct {
	Instructions PaymentInstructions `json:"instructions"`
	MessageID    int64               `json:"message_id" minimum:"1"`
	ValidFrom    *time.Time          `json:"valid_from,omitempty"`
}

// PersonPaymentVersion is current while RetiredAt is unset. Sender and SentAt
// are copied from the cited message when the version is written.
type PersonPaymentVersion struct {
	ID           int64               `json:"id"`
	Instructions PaymentInstructions `json:"instructions"`
	MessageID    *int64              `json:"message_id,omitempty" doc:"Unset after the cited message is deleted"`
	Sender       string              `json:"sender" doc:"Sender label as the archive showed it when the version was recorded; empty if policy withheld it then. Later policy changes do not alter it."`
	SentAt       time.Time           `json:"sent_at"`
	ValidFrom    time.Time           `json:"valid_from"`
	RetiredAt    *time.Time          `json:"retired_at,omitempty"`
	SupersededBy *int64              `json:"superseded_by,omitempty"`
}

// PersonPaymentList holds current versions first, then history; a write
// returns the ID of the version it created or retired.
type (
	PersonPaymentList struct {
		Versions []PersonPaymentVersion `json:"versions"`
	}
	PersonPaymentWriteResult struct {
		ID int64 `json:"id"`
	}
)

func validatePaymentInput(input *PersonPaymentInput) error {
	if input.MessageID <= 0 {
		return fmt.Errorf("%w: message_id is required", ErrPaymentInput)
	}
	if v := input.ValidFrom; v != nil {
		if year := v.UTC().Year(); year < 1 || year > 9999 {
			return fmt.Errorf("%w: valid_from must fall in the years 1 through 9999", ErrPaymentInput)
		}
	}
	in := &input.Instructions
	// Each field carries its fixed JSON name so a refusal can name the field,
	// never its value.
	type namedField struct {
		name  string
		value *string
	}
	fields := []namedField{{"method", &in.Method}, {"handle", &in.Handle}, {"note", &in.Note}}
	if w := in.Wire; w != nil {
		fields = append(fields, []namedField{
			{"wire.beneficiary", &w.Beneficiary}, {"wire.bank_name", &w.BankName}, {"wire.bank_address", &w.BankAddress},
			{"wire.account", &w.Account}, {"wire.iban", &w.IBAN}, {"wire.swift_bic", &w.SwiftBIC},
			{"wire.routing", &w.Routing}, {"wire.transit", &w.Transit}, {"wire.institution", &w.Institution},
			{"wire.intermediary_bank", &w.IntermediaryBank}, {"wire.currency", &w.Currency}, {"wire.reference", &w.Reference},
		}...)
	}
	for _, field := range fields {
		if *field.value = strings.TrimSpace(*field.value); len(*field.value) > maxPaymentFieldBytes {
			return fmt.Errorf("%w: %s exceeds %d bytes", ErrPaymentInput, field.name, maxPaymentFieldBytes)
		}
	}
	switch in.Method {
	case "wire":
		if in.Wire == nil || (in.Wire.Account == "" && in.Wire.IBAN == "") {
			return fmt.Errorf("%w: wire needs a wire block with account or iban", ErrPaymentInput)
		}
		return nil
	case "zelle", "interac", "cash_app", "venmo", "paypal", "wise":
		if in.Handle == "" {
			return fmt.Errorf("%w: this method needs a handle", ErrPaymentInput)
		}
	case "other":
		if in.Handle == "" && in.Note == "" {
			return fmt.Errorf("%w: other needs a handle or a note", ErrPaymentInput)
		}
	default:
		return fmt.Errorf("%w: method must be zelle, interac, cash_app, venmo, paypal, wise, wire, or other", ErrPaymentInput)
	}
	if in.Wire != nil {
		return fmt.Errorf("%w: only wire takes a wire block", ErrPaymentInput)
	}
	return nil
}

// WritePersonPaymentContext adds a version (previousID 0), replaces current
// version previousID with input, or retires it (nil input), and returns the
// new or retired version. It changes no person revision or vCard projection.
func (s *Store) WritePersonPaymentContext(
	ctx context.Context, personID, previousID int64, input *PersonPaymentInput,
) (int64, error) {
	if input == nil && previousID <= 0 {
		return 0, fmt.Errorf("%w: retire needs a version", ErrPaymentInput)
	}
	if input != nil {
		if err := validatePaymentInput(input); err != nil {
			return 0, err
		}
	}
	result, err := retryContendedWrite(ctx, s, "write person payment", func() (*int64, error) {
		id := previousID
		err := s.withTxContext(ctx, func(tx *loggedTx) error {
			// The row lock orders this write against a person delete.
			uid, err := paymentPersonUIDTx(ctx, tx, personID, s.dialect.SelectForUpdate())
			if err != nil {
				return err
			}
			if input != nil && previousID > 0 {
				// A replacement keeps the replaced version's UID, so a later
				// split leaves the edit with the person it came from.
				err = tx.QueryRowContext(ctx, `SELECT person_uid FROM person_payment_versions
					WHERE id = ? AND retired_at IS NULL AND `+paymentOwnedSQL,
					previousID, personID, personID).Scan(&uid)
				if errors.Is(err, sql.ErrNoRows) {
					return ErrPaymentConflict
				}
				if err != nil {
					return fmt.Errorf("read replaced payment version: %w", err)
				}
			}
			var successor any
			if input != nil {
				if id, err = s.insertPersonPaymentTx(ctx, tx, uid, input); err != nil {
					return err
				}
				successor = id
			}
			if previousID == 0 {
				return nil
			}
			res, err := tx.ExecContext(ctx, `UPDATE person_payment_versions
				SET retired_at = ?, superseded_by = ?
				WHERE id = ? AND retired_at IS NULL AND `+paymentOwnedSQL,
				time.Now().UTC(), successor, previousID, personID, personID)
			if err != nil {
				return fmt.Errorf("retire payment version: %w", err)
			}
			if affected, err := res.RowsAffected(); err != nil || affected != 1 {
				return errors.Join(ErrPaymentConflict, err)
			}
			return nil
		})
		return &id, err
	})
	if err != nil {
		return 0, err
	}
	return *result, nil
}

// paymentOwnedBy matches versions stored under the UID of the person whose ID
// is personExpr, or under a UID merged into that person.
func paymentOwnedBy(personExpr string) string {
	return `person_uid IN (SELECT payment_owner.vcard_uid FROM persons payment_owner
		WHERE payment_owner.id = ` + personExpr + `
	UNION SELECT retired_uid FROM person_uid_aliases WHERE surviving_person_id = ` + personExpr + `)`
}

// paymentOwnedSQL is paymentOwnedBy for a bound person ID; it takes the ID
// twice.
var paymentOwnedSQL = paymentOwnedBy("?")

func paymentPersonUIDTx(ctx context.Context, tx *loggedTx, personID int64, lock string) (string, error) {
	var uid string
	err := tx.QueryRowContext(ctx, `SELECT vcard_uid FROM persons WHERE id = ?`+lock, personID).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrPersonNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read person %d for payments: %w", personID, err)
	}
	return uid, nil
}

func (s *Store) insertPersonPaymentTx(ctx context.Context, tx *loggedTx, uid string, input *PersonPaymentInput) (int64, error) {
	// The label follows conversation policy, as in the owner's message view,
	// so a sender without Full-room support is stored as ''.
	var sender string
	var senderID sql.NullInt64
	var sentAt nullableTimestamp
	err := tx.QueryRowContext(ctx, `SELECT p.id, `+participantDisplaySQL+`,
			COALESCE(m.sent_at, m.received_at, m.internal_date)
		FROM messages m
		LEFT JOIN message_recipients mr ON mr.id = (
			SELECT mr2.id FROM message_recipients mr2
			WHERE mr2.message_id = m.id AND mr2.recipient_type = 'from'
			ORDER BY mr2.id LIMIT 1
		)
		LEFT JOIN participants p ON p.id = COALESCE(m.sender_id, mr.participant_id)
		WHERE m.id = ? AND m.deleted_at IS NULL`, input.MessageID).Scan(&senderID, &sender, &sentAt)
	// A deleted or deduplicated message is hidden like a missing one.
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: cite an archived message: no message with that ID", ErrPaymentInput)
	}
	if err == nil && (!senderID.Valid || !sentAt.Valid) {
		return 0, fmt.Errorf("%w: cite an archived message with a sender and a time", ErrPaymentInput)
	}
	if err != nil {
		return 0, fmt.Errorf("read cited message: %w", err)
	}
	validFrom := sentAt.Time
	if input.ValidFrom != nil {
		validFrom = *input.ValidFrom
	}
	instructions, err := json.Marshal(input.Instructions)
	if err != nil {
		return 0, fmt.Errorf("encode payment instructions: %w", err)
	}
	var id int64
	err = tx.QueryRowContext(ctx, `INSERT INTO person_payment_versions
		(person_uid, instructions, message_id, sender, sent_at, valid_from)
		VALUES (?, ?, ?, ?, ?, ?) RETURNING id`,
		uid, string(instructions), input.MessageID, sender, sentAt.Time.UTC(), validFrom.UTC()).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("insert payment version: %w", err)
	}
	return id, nil
}

// ListPersonPaymentsContext returns the versions stored under the person's
// UID or a merged alias, current first, then newest first. The read receipt
// (person UID, time, count) commits with the read; without it no data is
// returned.
func (s *Store) ListPersonPaymentsContext(ctx context.Context, personID int64) ([]PersonPaymentVersion, error) {
	result, err := retryContendedWrite(ctx, s, "list person payments", func() (*[]PersonPaymentVersion, error) {
		versions := []PersonPaymentVersion{}
		err := s.withTxContext(ctx, func(tx *loggedTx) error {
			uid, err := paymentPersonUIDTx(ctx, tx, personID, "")
			if err != nil {
				return err
			}
			rows, err := tx.QueryContext(ctx, `SELECT id, instructions, message_id, sender,
					sent_at, valid_from, retired_at, superseded_by
				FROM person_payment_versions WHERE `+paymentOwnedSQL+`
				ORDER BY CASE WHEN retired_at IS NULL THEN 0 ELSE 1 END, valid_from DESC, id DESC`, personID, personID)
			if err != nil {
				return fmt.Errorf("list payment versions: %w", err)
			}
			defer func() { _ = rows.Close() }()
			for rows.Next() {
				var v PersonPaymentVersion
				var instructions string
				if err := rows.Scan(&v.ID, &instructions, &v.MessageID, &v.Sender,
					&v.SentAt, &v.ValidFrom, &v.RetiredAt, &v.SupersededBy); err != nil {
					return fmt.Errorf("scan payment version: %w", err)
				}
				// Stored text fails closed with a fixed error that repeats none of it.
				if json.Unmarshal([]byte(instructions), &v.Instructions, json.RejectUnknownMembers(true)) != nil {
					return errStoredPaymentDecode
				}
				versions = append(versions, v)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("iterate payment versions: %w", err)
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO person_payment_reads
				(person_uid, read_at, version_count) VALUES (?, ?, ?)`,
				uid, time.Now().UTC(), len(versions))
			return err
		})
		return &versions, err
	})
	if err != nil {
		return nil, err
	}
	return *result, nil
}
