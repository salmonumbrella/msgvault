package store

import (
	"context"
	"fmt"
	"strings"
)

func (s *Store) migratePersonSweepBatchPurposeV2(ctx context.Context) error {
	const condition = `(
				(call_ordinal = 0 AND purpose IN ('primary', 'brief')) OR
				(call_ordinal = 1 AND purpose IN ('repair', 'brief_repair'))
			)`
	return s.migratePersonSweepBatchPurpose(ctx, condition, "'brief_repair'")
}

func (s *Store) migratePersonSweepBatchPurposeV3(ctx context.Context) error {
	const condition = `(
				(call_ordinal = 0 AND purpose IN ('primary', 'brief', 'note_capture')) OR
				(call_ordinal = 1 AND purpose IN ('repair', 'brief_repair', 'note_capture_repair'))
			)`
	return s.migratePersonSweepBatchPurpose(ctx, condition, "'note_capture_repair'")
}

// Use the same condition to validate existing rows and constrain new calls.
func (s *Store) migratePersonSweepBatchPurpose(ctx context.Context, condition, addedPurpose string) error {
	return s.runMaintenance(ctx, func(ctx context.Context, tx *loggedTx) error {
		if err := validatePersonSweepBatchPurposeRows(ctx, tx, condition); err != nil {
			return err
		}
		check := "CHECK " + condition
		if s.IsPostgreSQL() {
			return migratePersonSweepBatchPurposePostgreSQL(ctx, tx, check)
		}
		return migratePersonSweepBatchPurposeSQLite(ctx, tx, check, addedPurpose)
	})
}

func migratePersonSweepBatchPurposeSQLite(ctx context.Context, tx *loggedTx, check, addedPurpose string) error {
	var definition string
	if err := tx.QueryRowContext(ctx, `SELECT sql FROM sqlite_master
		WHERE type = 'table' AND name = 'person_sweep_batches'`).Scan(&definition); err != nil {
		return fmt.Errorf("inspect person sweep call journal purposes: %w", err)
	}
	if strings.Contains(definition, addedPurpose) {
		return nil
	}
	statements := []string{
		`DROP TABLE IF EXISTS person_sweep_batches_purpose_v2`,
		`CREATE TABLE person_sweep_batches_purpose_v2 (
			attempt_id TEXT NOT NULL REFERENCES person_sweep_attempts(id) ON DELETE CASCADE,
			batch_ordinal INTEGER NOT NULL CHECK (batch_ordinal >= 0),
			call_ordinal INTEGER NOT NULL DEFAULT 0 CHECK (call_ordinal IN (0, 1)),
			purpose TEXT NOT NULL DEFAULT 'primary',
			utc_day TEXT NOT NULL,
			reservation_id TEXT NOT NULL,
			budget_fingerprint TEXT NOT NULL,
			input_hash TEXT NOT NULL,
			item_count INTEGER NOT NULL CHECK (item_count >= 0),
			status TEXT NOT NULL CHECK (status IN ('reserved', 'running', 'succeeded', 'failed', 'cancelled')),
			provider_request_id TEXT NOT NULL DEFAULT '',
			reserved_requests INTEGER NOT NULL CHECK (reserved_requests >= 0),
			reserved_input_tokens INTEGER NOT NULL CHECK (reserved_input_tokens >= 0),
			reserved_output_tokens INTEGER NOT NULL CHECK (reserved_output_tokens >= 0),
			reserved_cost_micro_usd INTEGER NOT NULL CHECK (reserved_cost_micro_usd >= 0),
			actual_requests INTEGER NOT NULL DEFAULT 0 CHECK (actual_requests >= 0),
			actual_input_tokens INTEGER NOT NULL DEFAULT 0 CHECK (actual_input_tokens >= 0),
			actual_output_tokens INTEGER NOT NULL DEFAULT 0 CHECK (actual_output_tokens >= 0),
			actual_cost_micro_usd INTEGER NOT NULL DEFAULT 0 CHECK (actual_cost_micro_usd >= 0),
			latency_milliseconds INTEGER NOT NULL DEFAULT 0 CHECK (latency_milliseconds >= 0),
			failure_class TEXT NOT NULL DEFAULT '' CHECK (failure_class IN (
				'', 'policy', 'budget', 'lease_lost', 'rate_limited', 'timeout',
				'provider_http', 'invalid_output', 'archive_gap', 'internal'
			)),
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			completed_at TEXT,
			CONSTRAINT person_sweep_batches_call_coordinate_check ` + check + `,
			PRIMARY KEY (attempt_id, batch_ordinal, call_ordinal)
		)`,
		`INSERT INTO person_sweep_batches_purpose_v2 (
			attempt_id, batch_ordinal, call_ordinal, purpose, utc_day, reservation_id,
			budget_fingerprint, input_hash, item_count, status, provider_request_id,
			reserved_requests, reserved_input_tokens, reserved_output_tokens,
			reserved_cost_micro_usd, actual_requests, actual_input_tokens,
			actual_output_tokens, actual_cost_micro_usd, latency_milliseconds,
			failure_class, created_at, completed_at)
		 SELECT attempt_id, batch_ordinal, call_ordinal, purpose, utc_day, reservation_id,
			budget_fingerprint, input_hash, item_count, status, provider_request_id,
			reserved_requests, reserved_input_tokens, reserved_output_tokens,
			reserved_cost_micro_usd, actual_requests, actual_input_tokens,
			actual_output_tokens, actual_cost_micro_usd, latency_milliseconds,
			failure_class, created_at, completed_at
		 FROM person_sweep_batches`,
		`DROP TABLE person_sweep_batches`,
		`ALTER TABLE person_sweep_batches_purpose_v2 RENAME TO person_sweep_batches`,
	}
	for _, statement := range statements {
		if _, err := tx.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("rebuild person sweep call journal purposes: %w", err)
		}
	}
	return nil
}

func migratePersonSweepBatchPurposePostgreSQL(ctx context.Context, tx *loggedTx, check string) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE person_sweep_batches
		DROP CONSTRAINT IF EXISTS person_sweep_batches_call_coordinate_check`); err != nil {
		return fmt.Errorf("drop person sweep call journal purpose constraint: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE person_sweep_batches
		ADD CONSTRAINT person_sweep_batches_call_coordinate_check `+
		check); err != nil {
		return fmt.Errorf("create person sweep call journal purpose constraint: %w", err)
	}
	return nil
}

// validatePersonSweepBatchPurposeRows refuses to widen the constraint over rows
// the widened vocabulary would still reject, so a corrupt journal fails the
// upgrade loudly instead of at the next insert.
func validatePersonSweepBatchPurposeRows(ctx context.Context, tx *loggedTx, condition string) error {
	var invalid int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM person_sweep_batches
		WHERE NOT `+condition).Scan(&invalid); err != nil {
		return fmt.Errorf("validate person sweep call journal purposes: %w", err)
	}
	if invalid != 0 {
		return fmt.Errorf("person sweep call journal contains %d invalid purposes", invalid)
	}
	return nil
}
