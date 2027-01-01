package enrichment

import (
	"context"
	"errors"
	"slices"

	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/store/dbcore"
	"go.kenn.io/msgvault/internal/store/enrichment/ledger"
)

type PersonResearchSource struct {
	CanonicalURL string `json:"canonical_url"`
	Outcome      string `json:"outcome" enum:"cited,visited,failed,blocked,unsupported"`
}

type PersonResearchProvider struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
	Consent     bool   `json:"consent"`
	Notice      string `json:"notice,omitempty"`
	Waiting     bool   `json:"waiting"`
}

// Citation adds the current profile link status to a stored citation.
type Citation struct {
	ledger.Citation

	Saved bool `json:"saved"`
}

type PersonResearchAttempt struct {
	Provider  string                         `json:"provider"`
	Outcome   string                         `json:"outcome"`
	Attempt   PersonEnrichmentAttempt        `json:"attempt"`
	Findings  []ledger.PersonResearchFinding `json:"findings"`
	Citations []Citation                     `json:"citations"`
	Sources   []PersonResearchSource         `json:"sources"`
}

func (s *Store) ListPersonResearchContext(ctx context.Context, personID, beforeID int64, limit int) ([]PersonResearchAttempt, error) {
	if personID <= 0 {
		return nil, errors.New("research requires a positive person ID")
	}
	ctx, release, err := s.owner.BeginReadSnapshotContext(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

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
	links, err := s.owner.PersonResearchLinksContext(ctx, personID)
	if err != nil {
		return nil, err
	}
	findings, err := s.owner.ListPersonResearchFindingsContext(ctx, ids)
	if err != nil {
		return nil, err
	}
	profiles := map[string]personenrichment.ProviderProfile{}
	byID := make(map[int64]*PersonResearchAttempt, len(page))
	for i, a := range attempts {
		p, ok := profiles[a.ProfileFingerprint]
		if !ok {
			p, err = s.LoadProviderProfile(ctx, a.ProfileFingerprint)
			if err != nil {
				return nil, err
			}
			profiles[a.ProfileFingerprint] = p
		}
		cited := make([]Citation, len(citations[a.ID]))
		for j, c := range citations[a.ID] {
			cited[j] = Citation{Citation: c, Saved: links[c.CanonicalURL]}
		}
		page[i] = PersonResearchAttempt{
			Provider: p.Name, Outcome: Outcome(a, p),
			Attempt: a, Citations: cited,
			Sources: []PersonResearchSource{}, Findings: findings[a.ID],
		}
		byID[a.ID] = &page[i]
	}
	if err := s.loadResearchSources(ctx, ids, byID); err != nil {
		return nil, err
	}
	return page, nil
}

func (s *Store) loadResearchSources(ctx context.Context, ids []int64, byID map[int64]*PersonResearchAttempt) error {
	where, args := dbcore.InClause("attempt_id", ids)
	rows, err := s.db.QueryContext(ctx, `SELECT attempt_id, canonical_url, outcome
		FROM person_enrichment_attempt_sources
		WHERE `+where+` ORDER BY attempt_id, canonical_url, outcome`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var source PersonResearchSource
		if err := rows.Scan(&id, &source.CanonicalURL, &source.Outcome); err != nil {
			return err
		}
		byID[id].Sources = append(byID[id].Sources, source)
	}
	return rows.Err()
}

func Outcome(a PersonEnrichmentAttempt, p personenrichment.ProviderProfile) string {
	if a.TakenBackAt != nil {
		return "Taken back: you said this is another person"
	}
	if a.FailureClass != nil {
		switch personenrichment.FailureClass(*a.FailureClass) {
		case personenrichment.FailureOwnerRejected:
			return "Nothing saved: you said this is another person"
		case "missing_identity":
			if p.Kind == personenrichment.ProviderSixtyfour {
				return "Not sent: needs a name and a current company"
			}
			people, link := p.Mode == "people", slices.Contains(p.AllowedIdentifiers, personenrichment.IdentifierPublicProfileURL)
			pair := people && slices.Contains(p.AllowedIdentifiers, personenrichment.IdentifierName) && slices.Contains(p.AllowedIdentifiers, personenrichment.IdentifierCurrentCompany)
			switch {
			case link && pair:
				return "Not sent: needs a profile link, or a name and a current company"
			case pair:
				return "Not sent: needs a name and a current company"
			case link:
				return "Not sent: needs a profile link"
			case people:
				return `Not sent: "Details sent to the provider" must include public_profile_url, or both name and current_company`
			}
			return `Not sent: "Details sent to the provider" must include public_profile_url`
		case personenrichment.FailureCredentialRejected:
			return "Failed: the provider refused the API key"
		case personenrichment.FailurePaymentRequired:
			return "Failed: the provider account is out of credit"
		case personenrichment.FailurePolicy:
			return "Stopped: this person's details, or the provider's settings or consent, changed"
		case personenrichment.FailureProfileUnavailable:
			return "Stopped: the provider's settings or consent changed"
		case personenrichment.FailureInvalidOutput:
			return "Failed: msgvault couldn't use the provider's response"
		case personenrichment.FailureRateLimited:
			if a.State == "retry_wait" {
				return "Waiting to retry: the provider's rate limit was reached"
			}
			return "Failed: the provider's rate limit was reached"
		default: // Report the attempt state below.
		}
	}
	if a.State == "suppressed" {
		if a.AttemptCount > 0 {
			return "Nothing saved: this person opted out"
		}
		return "Not sent: this person opted out"
	}
	if outcome, ok := enrichmentStateOutcomes[a.State]; ok {
		return outcome
	}
	return "Unknown outcome"
}

var enrichmentStateOutcomes = map[string]string{
	"succeeded":         "Found",
	"identity_rejected": "Not saved: the provider didn't return this person",
	"terminal":          "Failed: the provider didn't answer or returned an error",
	"uncertain_start":   "No clear answer: the provider may still have accepted and charged for the lookup",
	"retry_wait":        "Waiting to retry after a temporary problem",
	"queued":            "Waiting to start",
	"starting":          "Starting the lookup",
	"pending":           "Waiting for the provider",
}
