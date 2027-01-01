package enrichment

import (
	"context"
	"errors"

	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/store/enrichment/ledger"
)

type PersonResearchSource struct {
	CanonicalURL string `json:"canonical_url"`
	Outcome      string `json:"outcome" enum:"cited,visited,failed,blocked,unsupported"`
}

type PersonResearchAttempt struct {
	Attempt   PersonEnrichmentAttempt        `json:"attempt"`
	Findings  []ledger.PersonResearchFinding `json:"findings"`
	Citations []ledger.Citation              `json:"citations"`
	Sources   []PersonResearchSource         `json:"sources"`
}

func (s *Store) ListPersonResearchContext(ctx context.Context, personID, beforeID int64, limit int) ([]PersonResearchAttempt, error) {
	if personID <= 0 {
		return nil, errors.New("research requires a positive person ID")
	}
	attempts, err := s.ListPersonEnrichmentAttemptsContext(ctx, PersonEnrichmentAttemptFilter{
		PersonID: personID, BeforeID: beforeID, Limit: limit,
	})
	if err != nil {
		return nil, err
	}
	page := make([]PersonResearchAttempt, len(attempts))
	if len(page) == 0 {
		return page, nil
	}
	ids := make([]int64, len(page))
	for i, a := range attempts {
		ids[i] = a.ID
	}
	citations, err := s.attemptCitations(ctx, ids)
	if err != nil {
		return nil, err
	}
	findings, err := s.owner.ListPersonResearchFindingsContext(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]*PersonResearchAttempt, len(page))
	for i, a := range attempts {
		page[i] = PersonResearchAttempt{
			Attempt: a, Citations: citations[a.ID],
			Sources: []PersonResearchSource{}, Findings: findings[a.ID],
		}
		byID[a.ID] = &page[i]
	}
	where, args := dbcore.InClause("attempt_id", ids)
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id, canonical_url, outcome
		FROM person_enrichment_attempt_sources
		WHERE `+where+` ORDER BY attempt_id, canonical_url, outcome`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var source PersonResearchSource
		if err := rows.Scan(&id, &source.CanonicalURL, &source.Outcome); err != nil {
			return nil, err
		}
		byID[id].Sources = append(byID[id].Sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return page, nil
}
