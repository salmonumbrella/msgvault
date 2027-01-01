package store

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"reflect"

	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/store/enrichment/ledger"
)

func (s *Store) ListPersonResearchContext(
	ctx context.Context, personID, beforeID int64, limit int,
) ([]enrichment.PersonResearchAttempt, error) {
	return enrichment.New(s).ListPersonResearchContext(ctx, personID, beforeID, limit)
}

// ListPersonResearchFindingsContext groups decisions and their supporting pages by lookup.
func (s *Store) ListPersonResearchFindingsContext(
	ctx context.Context, ids []int64,
) (map[int64][]ledger.PersonResearchFinding, error) {
	byID := make(map[int64][]ledger.PersonResearchFinding, len(ids))
	for _, id := range ids {
		byID[id] = []ledger.PersonResearchFinding{}
	}
	where, args := dbcore.InClause("a.id", ids)
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, d.decision_key, r.target_kind, r.target_key, d.action,
			CASE WHEN r.target_kind = 'employment' THEN 'Role' ELSE COALESCE(ad.label, r.target_key) END,
			COALESCE(ad.value_type, ''),
			COALESCE(CAST(c.normalized_value_json AS TEXT), c.submitted_value_json, ''),
			CASE WHEN r.target_kind = 'attribute' THEN EXISTS (
				SELECT 1 FROM person_attribute_values v
				WHERE v.id = d.projection_row_id AND v.person_id = a.person_id
					AND v.superseded_at IS NULL AND v.source_ref = ? || d.decision_key
			) ELSE j.id IS NOT NULL END, COALESCE(ac.citation_id, 0),
			j.title, j.role, j.department, j.location,
			j.start_year, j.start_month, j.start_day, j.end_year, j.end_month, j.end_day
		FROM person_enrichment_attempts a
		JOIN person_fact_generations g ON g.person_id = a.person_id AND g.generation_key = a.fact_generation_key
		JOIN person_fact_resolutions r ON r.generation_id = g.id
		JOIN person_fact_decisions d ON d.resolution_id = r.id AND d.person_id = a.person_id
		JOIN person_fact_claims c ON c.id = d.claim_id AND c.generation_id = g.id
		LEFT JOIN employments j ON r.target_kind = 'employment'
			AND j.id = d.projection_row_id AND j.person_id = a.person_id
			AND j.source_ref = ? || d.decision_key AND (`+s.dialect.BoolTrueExpr("j.is_current")+` OR j.end_year IS NOT NULL)
			AND j.organization_id = (
				WITH RECURSIVE orgs(id, merged_into_id) AS (
					SELECT id, merged_into_id FROM organizations WHERE id = d.resolved_organization_id
					UNION ALL
					SELECT o.id, o.merged_into_id FROM organizations o JOIN orgs ON o.id = orgs.merged_into_id
				)
				SELECT id FROM orgs WHERE merged_into_id IS NULL
			)
		LEFT JOIN attribute_definitions ad ON ad.universal_id = r.target_key
		LEFT JOIN person_fact_claim_evidence ce ON ce.claim_id = c.id
		LEFT JOIN person_fact_evidence e ON e.id = ce.evidence_id
		LEFT JOIN person_enrichment_citations cit ON cit.person_id = a.person_id
			AND cit.citation_key = e.source_ref AND cit.canonical_url = e.source_url
		LEFT JOIN person_enrichment_attempt_citations ac ON ac.attempt_id = a.id AND ac.citation_id = cit.id
		WHERE `+where+` ORDER BY a.id, d.id, ac.citation_id`, append([]any{personFactDecisionSourceRefPrefix, personFactDecisionSourceRefPrefix}, args...)...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id, citationID int64
		var f ledger.PersonResearchFinding
		var typ AttributeValueType
		var raw string
		var start, end PartialDate
		job := Employment{StartDate: &start, EndDate: &end}
		if err := rows.Scan(&id, &f.DecisionKey, &f.TargetKind, &f.TargetKey, &f.Action,
			&f.Label, &typ, &raw, &f.StillCurrent, &citationID,
			&job.Title, &job.Role, &job.Department, &job.Location,
			&start.Year, &start.Month, &start.Day, &end.Year, &end.Month, &end.Day); err != nil {
			return nil, err
		}
		findings := byID[id]
		if len(findings) == 0 || findings[len(findings)-1].DecisionKey != f.DecisionKey {
			f.Value = researchValue(&f, typ, raw, job)
			f.CitationIDs = []int64{}
			findings = append(findings, f)
			byID[id] = findings
		}
		last := &findings[len(findings)-1]
		if citationID != 0 && (len(last.CitationIDs) == 0 || last.CitationIDs[len(last.CitationIDs)-1] != citationID) {
			last.CitationIDs = append(last.CitationIDs, citationID)
		}
	}
	return byID, rows.Err()
}

func researchValue(f *ledger.PersonResearchFinding, typ AttributeValueType, raw string, current Employment) string {
	if f.TargetKind == personfacts.TargetEmployment {
		var job personfacts.EmploymentValue
		if json.Unmarshal([]byte(raw), &job) == nil {
			// The join checks organization identity across merges. Compare the
			// other projected fields because edits can preserve the source ref.
			f.StillCurrent = f.StillCurrent && reflect.DeepEqual(personFactEmploymentValue(current, job.Organization), job)
			title := cmp.Or(job.Title, job.Role)
			if title == "" {
				return job.Organization.Name
			}
			if job.Organization.Name == "" {
				return title
			}
			return title + " at " + job.Organization.Name
		}
		f.StillCurrent = false
	} else if value, err := personFactAttributeValueFromNormalized(AttributeDefinition{ValueType: typ}, personfacts.NormalizedValue{JSON: []byte(raw)}); err == nil {
		if text, err := value.CanonicalString(); err == nil {
			return text
		}
	}
	var text string
	if json.Unmarshal([]byte(raw), &text) == nil {
		return text
	}
	return raw
}
