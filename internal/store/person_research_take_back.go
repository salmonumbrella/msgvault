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
			var saved sql.NullString
			var generation sql.NullInt64
			var done bool
			err := tx.QueryRowContext(ctx, `SELECT take_back_result, completed_at IS NOT NULL,
				(SELECT g.id FROM person_fact_generations g
					WHERE g.person_id = a.person_id AND g.generation_key = a.fact_generation_key AND a.state = 'succeeded')
				FROM person_enrichment_attempts a WHERE person_id = ? AND id = ?`+s.dialect.SelectForUpdate(),
				personID, attemptID).Scan(&saved, &done, &generation)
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
				if err := s.withdrawResearchFactsTx(ctx, tx, personID, generation.Int64, answer); err != nil {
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
			// A binding created by a recorded lookup carries that lookup's completion time.
			_, err = tx.ExecContext(ctx, `DELETE FROM person_enrichment_provider_identities AS binding
				WHERE person_id = ? AND EXISTS (
					SELECT 1 FROM person_enrichment_attempt_identities i
					WHERE i.attempt_id = ? AND i.provider_namespace = binding.provider_namespace
						AND i.provider_person_id = binding.provider_person_id
				) AND EXISTS (
					SELECT COUNT(*) FROM person_enrichment_attempts a
					JOIN person_enrichment_attempt_identities i ON i.attempt_id = a.id
					WHERE a.person_id = binding.person_id AND i.provider_namespace = binding.provider_namespace
						AND i.provider_person_id = binding.provider_person_id
					HAVING COUNT(CASE WHEN a.completed_at = binding.verified_at THEN 1 END) > 0 AND COUNT(*) = COUNT(a.taken_back_at)
				)`, personID, attemptID)
			return err
		})
		return answer, err
	})
}

type researchWithdrawal struct {
	generationID int64
	changes      []personfacts.EvidenceStatusChange
	answer       *PersonResearchTakeBack
}

func (s *Store) withdrawResearchFactsTx(ctx context.Context, tx *loggedTx, personID, generationID int64, answer *PersonResearchTakeBack) error {
	if err := s.lockProfileIdentityKeyTxContext(ctx, tx, "person-fact-generation", personID); err != nil {
		return err
	}
	w := &researchWithdrawal{generationID: generationID, answer: answer}
	rows, err := tx.QueryContext(ctx, `SELECT e.id, e.evidence_key, e.source_version
		FROM person_fact_evidence e WHERE e.person_id = ? AND EXISTS (
			SELECT 1 FROM person_fact_claim_evidence ce
			JOIN person_fact_claims c ON c.id = ce.claim_id
			WHERE ce.evidence_id = e.id AND c.generation_id = ?
		) ORDER BY e.id`, personID, generationID)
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
	return s.resolvePolicyFactTargetsTx(ctx, tx, personID, evidence, "research-take-back", strconv.FormatInt(answer.AttemptID, 10), w)
}

func (w *researchWithdrawal) withdraw(
	ctx context.Context, s *Store, tx *loggedTx, personID int64, current []personfacts.CurrentProjection,
	claims []personfacts.ResolvedClaim, chronology map[string]personFactClaimChronology,
	resolver personfacts.Resolver, target personfacts.TargetDescriptor, definition *AttributeDefinition, resolvedAt, now time.Time,
) (bool, error) {
	label := "Role"
	if definition != nil {
		label = definition.Label
	}
	directions := make(map[string]string)
	touched := make(map[string]bool)
	for _, c := range claims {
		if c.Claim.Relation == personfacts.RelationSupport && c.Normalized != nil {
			key := personfacts.DirectionKey(resolver.Policy.Version, target, *c.Normalized)
			directions[c.ClaimKey] = key
			if chronology[c.ClaimKey].GenerationID == w.generationID {
				touched[key] = true
			}
		}
	}

	// A job can be revised in place. Only its last writer describes the saved value.
	rows, err := tx.QueryContext(ctx, `SELECT d.projection_row_id, c.claim_key, r.generation_id, r.resolved_at,
		COALESCE(v.source_ref, j.source_ref, '') = ? || d.decision_key,
		COALESCE(j.source = 'user', FALSE) OR EXISTS (
			SELECT 1 FROM person_attribute_values u WHERE u.person_id = v.person_id
				AND u.definition_id = v.definition_id AND u.ordinal = v.ordinal
				AND u.superseded_at IS NULL AND u.source = 'user'),
		j.description IS NOT NULL OR j.address_id IS NOT NULL OR COALESCE(NOT j.is_current AND j.end_year IS NULL, FALSE)
		FROM person_fact_resolutions r
		JOIN person_fact_decisions d ON d.resolution_id = r.id
		JOIN person_fact_claims c ON c.id = d.claim_id
		LEFT JOIN person_attribute_values v ON d.projection_kind = 'person_attribute'
			AND v.id = d.projection_row_id AND v.person_id = r.person_id
		LEFT JOIN employments j ON d.projection_kind = 'employment'
			AND j.id = d.projection_row_id AND j.person_id = r.person_id
		WHERE r.person_id = ? AND r.target_kind = ? AND r.target_key = ?
			AND d.action = 'applied' AND d.projection_row_id IS NOT NULL ORDER BY d.id DESC`,
		personFactDecisionSourceRefPrefix, personID, target.Kind, target.Key)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	type save struct {
		id, generation int64
		at             personFactTimestamp
		direction      string
		owner, extra   bool
	}
	var saves []save
	seen := make(map[int64]bool)
	for rows.Next() {
		var row save
		var claim string
		var owned bool
		if err := rows.Scan(&row.id, &claim, &row.generation, &row.at, &owned, &row.owner, &row.extra); err != nil {
			return false, err
		}
		if seen[row.id] {
			continue
		}
		seen[row.id] = true
		row.direction = directions[claim]
		if touched[row.direction] && (owned || row.owner) {
			saves = append(saves, row)
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}

	// Replay from an empty field. Permission changes and pins affect future writes,
	// not whether the remaining evidence could justify the original save.
	supported := func(direction string, generation int64, at time.Time) (bool, error) {
		var candidates []personfacts.ResolvedClaim
		for _, c := range claims {
			if generation == 0 || chronology[c.ClaimKey].GenerationID <= generation {
				c.Claim.Target.Revision = target.Revision
				candidates = append(candidates, c)
			}
		}
		if target.Kind == personfacts.TargetEmployment {
			var err error
			candidates, err = s.reconcilePersonFactEmploymentClaimsTx(ctx, tx, personID, candidates, chronology, resolver, false)
			if err != nil {
				return false, err
			}
		}
		input, _ := personFactResolverClaims(candidates)
		result, err := resolver.Resolve(personfacts.ResolutionInput{
			PersonID: personID, Target: target, ResolvedAt: at, Claims: input,
			Policy: personfacts.PolicyContext{AllowSensitive: true},
		})
		if err != nil {
			return false, err
		}
		if target.Kind == personfacts.TargetEmployment {
			if err := reconcilePersonFactEmploymentCompetition(&result, candidates); err != nil {
				return false, err
			}
		}
		for _, decision := range result.Decisions {
			if decision.Action == personfacts.DecisionApplied && directions[decision.ClaimKey] == direction {
				return true, nil
			}
		}
		return false, nil
	}
	live := make(map[int64]personfacts.CurrentProjection, len(current))
	for _, item := range current {
		live[item.Ref.RowID] = item
	}
	changed := false
	for _, row := range saves {
		item, present := live[row.id]
		if !present && !row.owner {
			continue
		}
		if ok, err := supported(row.direction, row.generation, row.at.Time); err != nil {
			return false, err
		} else if ok {
			continue
		}
		if row.owner || row.extra || personfacts.DirectionKey(resolver.Policy.Version, target, item.Normalized) != row.direction {
			if row.owner || target.Kind == personfacts.TargetEmployment {
				w.answer.Kept = append(w.answer.Kept, label)
			}
			continue
		}
		if ok, err := supported(row.direction, 0, resolvedAt); err != nil {
			return false, err
		} else if ok {
			continue
		}
		if target.Kind == personfacts.TargetEmployment {
			job, err := getEmploymentTx(ctx, tx, row.id)
			if err != nil {
				return false, err
			}
			if _, err = retractEmploymentProjectionTx(ctx, tx, job); err != nil {
				return false, err
			}
		} else {
			until := now
			if until.Before(item.ActiveFrom) {
				until = item.ActiveFrom
			}
			if _, err := s.closePersonAttributeValueTx(ctx, tx, row.id, until, now); err != nil {
				return false, err
			}
		}
		w.answer.Removed = append(w.answer.Removed, label)
		changed = true
	}
	return changed, nil
}
