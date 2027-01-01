package store

import (
	"context"
	"database/sql"
	"encoding/json/v2"
	"errors"
	"strconv"
	"time"

	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/store/enrichment/ledger"
)

type PersonResearchTakeBack struct {
	AttemptID int64    `json:"attempt_id"`
	Removed   []string `json:"removed"`
	Kept      []string `json:"kept"`
}

func ownerRejectedResearchTx(
	ctx context.Context, tx *loggedTx, commit personenrichment.ClaimCommit, ids []personenrichment.ProviderPersonID,
) (bool, error) {
	var refused bool
	if len(ids) == 0 {
		if !commit.IdentityAssessment.Accepted {
			return false, nil
		}
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (
			SELECT 1 FROM person_enrichment_attempts a
			JOIN person_enrichment_profiles p ON p.fingerprint = a.profile_fingerprint
			WHERE a.person_id = ? AND p.provider_namespace = ? AND a.state = 'succeeded'
				AND a.taken_back_at IS NOT NULL
				AND a.payload_hash = (SELECT payload_hash FROM person_enrichment_attempts WHERE id = ?)
				AND NOT EXISTS (SELECT 1 FROM person_enrichment_attempt_identities i WHERE i.attempt_id = a.id))`,
			commit.PersonID, commit.ProviderNamespace, commit.AttemptID).Scan(&refused)
		return refused, err
	}
	keys := make([]string, len(ids))
	for n, id := range ids {
		keys[n] = id.ID
	}
	where, args := dbcore.InClause("i.provider_person_id", keys)
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM person_enrichment_attempts a
		JOIN person_enrichment_attempt_identities i ON i.attempt_id = a.id
		WHERE a.person_id = ? AND a.taken_back_at IS NOT NULL AND i.provider_namespace = ? AND `+where+`)`,
		append([]any{commit.PersonID, commit.ProviderNamespace}, args...)...).Scan(&refused)
	return refused, err
}

func (s *Store) TakeBackPersonResearchAttemptContext(ctx context.Context, personID, attemptID int64) (*PersonResearchTakeBack, error) {
	return retryContendedWrite(ctx, s, "take back person research", func() (*PersonResearchTakeBack, error) {
		answer := &PersonResearchTakeBack{AttemptID: attemptID, Removed: []string{}, Kept: []string{}}
		err := s.withConversationPolicyPublicationLogged(ctx, func(tx *loggedTx) error {
			if err := ledger.LockAuthority(ctx, s.coreTx(tx)); err != nil {
				return err
			}
			if err := s.lockAttributeDefinitionCatalogTx(ctx, tx, false); err != nil {
				return err
			}
			if _, err := ledger.LockPerson(ctx, s.coreTx(tx), personID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return ErrProfileValueNotFound
				}
				return err
			}
			var saved, generation sql.NullString
			var fingerprint string
			var done bool
			err := tx.QueryRowContext(ctx, `SELECT take_back_result, completed_at IS NOT NULL,
				CASE WHEN state = 'succeeded' THEN fact_generation_key END, profile_fingerprint
				FROM person_enrichment_attempts WHERE person_id = ? AND id = ?`+s.dialect.SelectForUpdate(),
				personID, attemptID).Scan(&saved, &done, &generation, &fingerprint)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrProfileValueNotFound
			}
			if err != nil {
				return err
			}
			if saved.Valid {
				return json.Unmarshal([]byte(saved.String), answer)
			}
			if !done {
				return enrichment.ErrResearchInProgress
			}
			if generation.Valid {
				if err := s.withdrawResearchFactsTx(ctx, tx, personID, generation.String, fingerprint, answer); err != nil {
					return err
				}
			}
			data, err := json.Marshal(answer)
			if err != nil {
				return err
			}
			if _, err = tx.ExecContext(ctx, `UPDATE person_enrichment_attempts
				SET taken_back_at = ?, take_back_result = ? WHERE id = ?`,
				s.personEnrichmentTime(), string(data), attemptID); err != nil {
				return err
			}
			// Older successful attempts have no recorded IDs and may still support this binding.
			_, err = tx.ExecContext(ctx, `DELETE FROM person_enrichment_provider_identities AS binding
				WHERE person_id = ? AND EXISTS (
					SELECT 1 FROM person_enrichment_attempt_identities i
					WHERE i.attempt_id = ? AND i.provider_namespace = binding.provider_namespace
						AND i.provider_person_id = binding.provider_person_id
				) AND NOT EXISTS (
					SELECT 1 FROM person_enrichment_attempts a
					JOIN person_enrichment_profiles p ON p.fingerprint = a.profile_fingerprint
					LEFT JOIN person_enrichment_attempt_identities i ON i.attempt_id = a.id
					WHERE a.person_id = binding.person_id AND a.state = 'succeeded'
						AND p.provider_namespace = binding.provider_namespace
						AND ((i.attempt_id IS NULL AND a.generated_schema = FALSE)
							OR (a.taken_back_at IS NULL AND i.provider_person_id = binding.provider_person_id))
				)`, personID, attemptID)
			return err
		})
		return answer, err
	})
}

type researchWithdrawal struct {
	policy  personfacts.PolicyContext
	changes []personfacts.EvidenceStatusChange
	rows    map[personfacts.ProjectionRef]string
	answer  *PersonResearchTakeBack
}

func (s *Store) withdrawResearchFactsTx(ctx context.Context, tx *loggedTx, personID int64, generation, fingerprint string, answer *PersonResearchTakeBack) error {
	if err := s.lockProfileIdentityKeyTxContext(ctx, tx, "person-fact-generation", personID); err != nil {
		return err
	}
	policy, err := s.personFactProfilePolicyTx(ctx, tx, fingerprint)
	if err != nil {
		return err
	}
	w := &researchWithdrawal{policy: policy, answer: answer, rows: make(map[personfacts.ProjectionRef]string)}
	rows, err := tx.QueryContext(ctx, `SELECT e.id, e.evidence_key, e.source_version
		FROM person_fact_evidence e WHERE e.person_id = ? AND EXISTS (
			SELECT 1 FROM person_fact_claim_evidence ce
			JOIN person_fact_claims c ON c.id = ce.claim_id
			JOIN person_fact_generations g ON g.id = c.generation_id
			WHERE ce.evidence_id = e.id AND g.generation_key = ? AND g.person_id = e.person_id
		) ORDER BY e.id`, personID, generation)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var evidence []int64
	for rows.Next() {
		var id int64
		change := personfacts.EvidenceStatusChange{Reason: personfacts.EvidenceStatusIdentityReassigned}
		if err := rows.Scan(&id, &change.EvidenceKey, &change.SourceVersion); err != nil {
			return err
		}
		evidence = append(evidence, id)
		w.changes = append(w.changes, change)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := s.researchFindings(ctx, tx, nil, personID, w); err != nil {
		return err
	}
	return s.resolvePolicyFactTargetsTx(ctx, tx, personID, evidence, "research-take-back", strconv.FormatInt(answer.AttemptID, 10), w)
}

func (w *researchWithdrawal) withdraw(
	ctx context.Context, s *Store, tx *loggedTx, personID int64, current []personfacts.CurrentProjection,
	claims []personfacts.ResolvedClaim, resolver personfacts.Resolver, target personfacts.TargetDescriptor,
	resolvedAt, now time.Time,
) ([]personfacts.CurrentProjection, error) {
	// Resolve once without pins or current values to find values the remaining claims would save.
	resolverClaims, _ := personFactResolverClaims(claims)
	resolution, err := resolver.Resolve(personfacts.ResolutionInput{
		PersonID: personID, Target: target, ResolvedAt: resolvedAt, Policy: w.policy, Claims: resolverClaims,
	})
	if err != nil {
		return nil, err
	}
	applied := make(map[string]bool)
	for _, decision := range resolution.Decisions {
		if decision.Action == personfacts.DecisionApplied {
			applied[decision.ClaimKey] = true
		}
	}
	supported := make(map[string]bool)
	for _, claim := range claims {
		if applied[claim.ClaimKey] && claim.Claim.Relation == personfacts.RelationSupport && claim.Normalized != nil {
			supported[personfacts.DirectionKey(resolver.Policy.Version, target, *claim.Normalized)] = true
		}
	}
	var removed []personfacts.CurrentProjection
	for _, item := range current {
		if _, ok := w.rows[item.Ref]; !ok {
			continue
		}
		if supported[personfacts.DirectionKey(resolver.Policy.Version, target, item.Normalized)] {
			continue
		}
		if item.Ref.Kind == personFactProjectionKindEmployment {
			job, err := getEmploymentTx(ctx, tx, item.Ref.RowID)
			if err != nil {
				return nil, err
			}
			if _, err = retractEmploymentProjectionTx(ctx, tx, job); err != nil {
				return nil, err
			}
		} else {
			until := now
			if until.Before(item.ActiveFrom) {
				until = item.ActiveFrom
			}
			if _, err := s.closePersonAttributeValueTx(ctx, tx, item.Ref.RowID, until, now); err != nil {
				return nil, err
			}
		}
		removed = append(removed, item)
	}
	return removed, nil
}
