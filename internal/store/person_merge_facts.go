package store

import (
	"context"
	"fmt"
)

// Move only cited evidence. Evidence used solely by a brief stays with that brief.
func movePersonFactLedgerTx(ctx context.Context, tx *loggedTx, survivorID, absorbedID int64) error {
	for _, query := range []string{
		`UPDATE person_fact_generations SET person_id = ? WHERE person_id = ?`,
		`UPDATE person_fact_claims SET person_id = ? WHERE person_id = ?`,
		`UPDATE person_fact_resolutions SET person_id = ? WHERE person_id = ?`,
		`UPDATE person_fact_decisions SET person_id = ? WHERE person_id = ?`,
		`UPDATE person_fact_evidence_status_events SET person_id = ? WHERE person_id = ?
			AND EXISTS (SELECT 1 FROM person_fact_claim_evidence ce
				WHERE ce.evidence_id = person_fact_evidence_status_events.evidence_id)`,
	} {
		if _, err := tx.ExecContext(ctx, query, survivorID, absorbedID); err != nil {
			return fmt.Errorf("move person fact ledger: %w", err)
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE person_fact_evidence SET person_id = ?, subject_person_id = ?
		WHERE person_id = ? AND EXISTS (SELECT 1 FROM person_fact_claim_evidence ce
			WHERE ce.evidence_id = person_fact_evidence.id)`, survivorID, survivorID, absorbedID)
	return err
}

// The split journal has restored the generations. Follow their claims to
// include decisions and status changes made after the merge.
func returnPersonFactLedgerTx(ctx context.Context, tx *loggedTx, sourceID, newID int64) error {
	for _, query := range []string{
		`UPDATE person_fact_claims SET person_id = ? WHERE person_id = ?
			AND generation_id IN (SELECT id FROM person_fact_generations WHERE person_id = ?)`,
		`UPDATE person_fact_resolutions SET person_id = ? WHERE person_id = ?
			AND generation_id IN (SELECT id FROM person_fact_generations WHERE person_id = ?)`,
	} {
		if _, err := tx.ExecContext(ctx, query, newID, sourceID, newID); err != nil {
			return fmt.Errorf("return person fact generation rows: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE person_fact_evidence SET person_id = ?, subject_person_id = ?
		WHERE person_id = ? AND id IN (SELECT ce.evidence_id FROM person_fact_claim_evidence ce
			JOIN person_fact_claims c ON c.id = ce.claim_id WHERE c.person_id = ?)`, newID, newID, sourceID, newID); err != nil {
		return fmt.Errorf("return person fact evidence: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE person_fact_evidence_status_events SET person_id = ?
		WHERE person_id = ? AND evidence_id IN (SELECT id FROM person_fact_evidence WHERE person_id = ?)`,
		newID, sourceID, newID); err != nil {
		return fmt.Errorf("return person fact evidence statuses: %w", err)
	}
	_, err := tx.ExecContext(ctx, `UPDATE person_fact_decisions SET person_id = ? WHERE person_id = ?
		AND (resolution_id IN (SELECT id FROM person_fact_resolutions WHERE person_id = ?)
			OR claim_id IN (SELECT id FROM person_fact_claims WHERE person_id = ?))`, newID, sourceID, newID, newID)
	return err
}
