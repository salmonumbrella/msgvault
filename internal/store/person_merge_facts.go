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
func (s *Store) returnPersonFactLedgerTx(
	ctx context.Context, tx *loggedTx, sourceID, newID int64, survivorJobs []int64,
) error {
	const generation = ` SET person_id = ? WHERE person_id = ?
		AND generation_id IN (SELECT id FROM person_fact_generations WHERE person_id = ?)`
	for _, query := range []string{"UPDATE person_fact_claims" + generation, "UPDATE person_fact_resolutions" + generation} {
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
	// Later sweeps may have written new values backed by the restored claims.
	const returning = `person_id = ?
		AND (resolution_id IN (SELECT id FROM person_fact_resolutions WHERE person_id = ?)
			OR claim_id IN (SELECT id FROM person_fact_claims WHERE person_id = ?))`
	const leftover = `person_id = ? AND source_ref IN (
		SELECT ? || decision_key FROM person_fact_decisions WHERE ` + returning + `)`
	const current = `active_until IS NULL AND superseded_at IS NULL AND ` + leftover
	args := []any{sourceID, personFactDecisionSourceRefPrefix, sourceID, newID, newID}
	if _, err := tx.ExecContext(ctx, `UPDATE person_attribute_values SET person_id = ?
		WHERE NOT EXISTS (SELECT 1 FROM person_attribute_values restored
			WHERE restored.person_id = ? AND restored.definition_id = person_attribute_values.definition_id
			AND restored.ordinal = person_attribute_values.ordinal
			AND restored.active_until IS NULL AND restored.superseded_at IS NULL)
		AND `+current, append([]any{newID, newID}, args...)...); err != nil {
		return fmt.Errorf("return split person fact attributes: %w", err)
	}
	// Close conflicts no earlier than the value's start time.
	now := s.dialect.Now()
	if _, err := tx.ExecContext(ctx, `UPDATE person_attribute_values SET
		active_until = CASE WHEN `+now+` < active_from THEN active_from ELSE `+now+` END,
		superseded_at = `+now+` WHERE `+current, args...); err != nil {
		return fmt.Errorf("close duplicate split person fact attributes: %w", err)
	}

	// A sweep can revise a pre-merge job in place. It still belongs to the survivor.
	jobs := `UPDATE employments SET person_id = ?, revision = revision + 1, updated_at = ` + now + `,
		is_primary = CASE WHEN EXISTS (SELECT 1 FROM employments WHERE person_id = ?
			AND ` + s.dialect.BoolTrueExpr("is_current") + ` AND ` + s.dialect.BoolTrueExpr("is_primary") + `)
			THEN FALSE ELSE is_primary END WHERE ` + leftover
	if marks, ids := sortedIDPlaceholders(survivorJobs); len(ids) > 0 {
		jobs += " AND id NOT IN (" + marks + ")"
		args = append(args, ids...)
	}
	if _, err := tx.ExecContext(ctx, jobs, append([]any{newID, newID}, args...)...); err != nil {
		return fmt.Errorf("return split person fact jobs: %w", err)
	}
	// A later sweep can resolve a restored claim in a generation that
	// stays with the survivor. Preserve that resolution before repointing.
	if _, err := tx.ExecContext(ctx, `INSERT INTO person_fact_resolutions
		(person_id, generation_id, target_kind, target_key, target_revision,
		 resolver_version, input_fingerprint, provider_policy_fingerprint, resolved_at)
		SELECT c.person_id, c.generation_id, r.target_kind, r.target_key, r.target_revision,
			r.resolver_version, r.input_fingerprint, r.provider_policy_fingerprint, r.resolved_at
		FROM person_fact_decisions d
		JOIN person_fact_claims c ON c.id = d.claim_id
		JOIN person_fact_resolutions r ON r.id = d.resolution_id
		WHERE d.person_id = ? AND c.person_id = ? AND r.generation_id <> c.generation_id
		ON CONFLICT DO NOTHING`, sourceID, newID); err != nil {
		return fmt.Errorf("copy split person fact resolutions: %w", err)
	}
	_, err := tx.ExecContext(ctx, `UPDATE person_fact_decisions SET person_id = ?,
		resolution_id = COALESCE((SELECT restored.id FROM person_fact_claims c
			JOIN person_fact_resolutions restored ON restored.generation_id = c.generation_id
			JOIN person_fact_resolutions original ON original.target_kind = restored.target_kind
				AND original.target_key = restored.target_key
				AND original.resolver_version = restored.resolver_version
				AND original.input_fingerprint = restored.input_fingerprint
			WHERE c.id = person_fact_decisions.claim_id AND c.person_id = ?
				AND original.id = person_fact_decisions.resolution_id), resolution_id)
		WHERE `+returning, newID, newID, sourceID, newID, newID)
	return err
}
