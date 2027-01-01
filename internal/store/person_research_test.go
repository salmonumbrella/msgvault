package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/store/enrichment/ledger"
)

func TestListPersonResearch(t *testing.T) {
	ctx := t.Context()
	st, id, _ := newPersonFactProjectionStore(t)
	f := enrichmentResultWithTarget(t, st, id, "employment", `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer"}`)
	role := personenrichment.Citation{Key: "citation-role", URL: "https://company.example/team", RetrievedAt: f.now}
	f.result.Citations = append(f.result.Citations, role)
	f.result.Claims[1].Evidence[0].SourceRef = role.Key
	f.result.SourceAttempts = append(f.result.SourceAttempts, personenrichment.SourceAttempt{URL: role.URL, Outcome: "cited", ObservedAt: f.now})
	f.reseal(t)
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	first := f.attempt.ID
	f.beginRefresh(t)
	require.NoError(t, f.repo.MarkTerminal(ctx, f.attempt.Token, personenrichment.SafeFailure{
		Class: personenrichment.FailureInvalidOutput, Message: "invalid provider output",
	}))
	page, err := f.repo.ListPersonResearchContext(ctx, id, 1<<31, 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Equal(t, f.attempt.ID, page[0].Attempt.ID)
	assert.Empty(t, page[0].Findings)

	history, err := f.repo.ListPersonResearchContext(ctx, id, page[0].Attempt.ID, 20)
	require.NoError(t, err)
	require.Len(t, history, 1)
	got := history[0]
	assert.Equal(t, first, got.Attempt.ID)
	require.Len(t, got.Citations, 2)
	assert.Equal(t, f.result.Citations[0].URL, got.Citations[0].CanonicalURL)
	assert.Equal(t, role.URL, got.Citations[1].CanonicalURL)
	assert.ElementsMatch(t, []enrichment.PersonResearchSource{
		{CanonicalURL: role.URL, Outcome: "cited"},
		{CanonicalURL: f.result.SourceAttempts[0].URL, Outcome: "cited"},
		{CanonicalURL: f.result.SourceAttempts[1].URL, Outcome: "visited"},
	}, got.Sources)
	require.Len(t, got.Findings, 2)
	for _, finding := range got.Findings {
		assert.NotEmpty(t, finding.DecisionKey)
		assert.Equal(t, personfacts.DecisionApplied, finding.Action)
		assert.True(t, finding.StillCurrent)
		if finding.TargetKind == personfacts.TargetEmployment {
			assert.Equal(t, []int64{got.Citations[1].ID}, finding.CitationIDs)
			assert.Equal(t, "Role", finding.Label)
			assert.Equal(t, "Engineer at Example Company", finding.Value)
		} else {
			assert.Equal(t, []int64{got.Citations[0].ID}, finding.CitationIDs)
			assert.Equal(t, AttributeUniversalIDPrimaryChannel, finding.TargetKey)
			assert.Equal(t, "Primary channel", finding.Label)
			assert.Equal(t, "chat", finding.Value)
		}
	}
	current, err := st.ListPersonAttributeValuesContext(ctx, id, PersonAttributeQuery{DefinitionSlug: AttributeSlugPrimaryChannel})
	require.NoError(t, err)
	require.Len(t, current, 1)
	_, err = st.SetPersonAttributeValueContext(ctx, PersonAttributeValueInput{
		PersonID: id, DefinitionSlug: AttributeSlugPrimaryChannel, Source: ProvenanceUser, Actor: new("owner"),
		Value: AttributeValue{Type: AttributeValueText, Text: new("email")}, ExpectedValueID: &current[0].ID,
	})
	require.NoError(t, err)
	page, err = f.repo.ListPersonResearchContext(ctx, id, 0, 20)
	require.NoError(t, err)
	require.Len(t, page, 2)
	require.Len(t, page[1].Findings, 2)
	for _, finding := range page[1].Findings {
		assert.Equal(t, finding.TargetKind == personfacts.TargetEmployment, finding.StillCurrent)
	}
}

func TestListPersonResearchEmployment(t *testing.T) {
	for _, change := range []string{"merge", "retitle", "end", "past"} {
		t.Run(change, func(t *testing.T) {
			ctx := t.Context()
			st, id, _ := newPersonFactProjectionStore(t)
			value := `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer"}`
			if change == "past" {
				value = `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer","end_date":{"year":2020}}`
			}
			f := enrichmentResultWithTarget(t, st, id, "employment", value)
			_, err := st.CommitEnrichmentClaims(ctx, f.commit)
			require.NoError(t, err)
			jobs, err := st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			job := jobs[0]
			switch change {
			case "merge":
				org, err := st.GetOrganizationContext(ctx, job.OrganizationID)
				require.NoError(t, err)
				root, err := st.CreateOrganizationContext(ctx, OrganizationInput{Name: "Example Group", Kind: OrganizationKindCompany})
				require.NoError(t, err)
				_, err = st.MergeOrganizationsContext(ctx, root.ID, root.Revision, org.ID, org.Revision)
				require.NoError(t, err)
			case "retitle":
				_, err = st.UpdateEmploymentContext(ctx, job.ID, job.Revision, EmploymentInput{
					PersonID: id, OrganizationID: job.OrganizationID, Title: new("Manager"),
					IsCurrent: &job.IsCurrent, Source: job.Source, SourceRef: job.SourceRef,
				})
				require.NoError(t, err)
			case "end":
				end, err := ParsePartialDate("2026-12")
				require.NoError(t, err)
				_, err = st.EndEmploymentContext(ctx, job.ID, job.Revision, end)
				require.NoError(t, err)
			}
			page, err := f.repo.ListPersonResearchContext(ctx, id, 0, 1)
			require.NoError(t, err)
			require.Len(t, page, 1)
			for _, finding := range page[0].Findings {
				if finding.TargetKind == personfacts.TargetEmployment {
					assert.Equal(t, change == "merge" || change == "past", finding.StillCurrent)
					return
				}
			}
			require.Fail(t, "missing employment finding")
		})
	}
}

type researchCommitOnRead struct {
	*Store

	commit func()
}

func (s researchCommitOnRead) ListPersonResearchFindingsContext(ctx context.Context, ids []int64) (map[int64][]ledger.PersonResearchFinding, error) {
	s.commit()
	return s.Store.ListPersonResearchFindingsContext(ctx, ids)
}

func TestListPersonResearchSnapshot(t *testing.T) {
	f := newEnrichmentResultFixture(t)
	ctx := t.Context()
	// Finish the pending lookup between the citation and finding reads.
	repo := enrichment.New(researchCommitOnRead{f.store, func() {
		outcome, err := f.store.CommitEnrichmentClaims(ctx, f.commit)
		require.NoError(t, err)
		require.Equal(t, personenrichment.ClaimApplied, outcome.Status)
	}})
	page, err := repo.ListPersonResearchContext(ctx, f.person.ID, 0, 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	assert.Nil(t, page[0].Attempt.FactGenerationKey)
	assert.Empty(t, page[0].Citations)
	assert.Empty(t, page[0].Findings)
	assert.Empty(t, page[0].Sources)

	f.beginRefresh(t)
	f.result.RequestID = "refresh-request"
	f.result.JobID = "refresh-job"
	f.result.Claims = f.result.Claims[:1]
	f.result.Claims[0].SubmittedValue = []byte(`"email"`)
	f.reseal(t)
	_, err = f.store.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)

	page, err = f.repo.ListPersonResearchContext(ctx, f.person.ID, 0, 1)
	require.NoError(t, err)
	require.Len(t, page, 1)
	require.Len(t, page[0].Findings, 1)
	assert.Equal(t, "email", page[0].Findings[0].Value)
}

func TestSavePersonResearchLink(t *testing.T) {
	ctx := t.Context()
	st, id := newPersonFactLedgerStore(t)
	participant, err := st.EnsureParticipant("other@example.com", "Other", "example.com")
	require.NoError(t, err)
	other, _, err := st.CreatePersonFromParticipantContext(ctx, participant)
	require.NoError(t, err)
	citation := func(url string) int64 {
		var cid int64
		require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`INSERT INTO person_enrichment_citations
			(person_id, citation_key, canonical_url, title, publisher, excerpt, retrieved_at)
			VALUES (?,?,?,'','','',CURRENT_TIMESTAMP) RETURNING id`), id, url, url).Scan(&cid))
		return cid
	}
	_, err = st.SavePersonResearchLinkContext(ctx, id, citation("ftp://example.com/page"))
	require.ErrorIs(t, err, ErrUnsupportedURL)
	const url = "http://profiles.example.com/alex"
	cid := citation(url)
	_, err = st.SavePersonResearchLinkContext(ctx, other.ID, cid)
	require.ErrorIs(t, err, ErrProfileValueNotFound)
	existing, err := st.AddPersonContactPointContext(ctx, id, PersonContactPointInput{AddressKind: ContactAddressURL, OriginalValue: "http://PROFILES.example.com/alex", Envelope: ValueEnvelopeInput{Source: ProvenanceUser}})
	require.NoError(t, err)
	_, err = st.SavePersonResearchLinkContext(ctx, id, cid)
	require.ErrorIs(t, err, ErrContactPointExists)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, id, existing.Envelope.ID, nil))
	point, err := st.SavePersonResearchLinkContext(ctx, id, cid)
	require.NoError(t, err)
	assert.Equal(t, ProvenanceUser, point.Envelope.Source)
	assert.Equal(t, new(fmt.Sprintf("person_enrichment_citation:%d", cid)), point.Envelope.SourceRef)
	input, err := st.LoadRequestInput(ctx, personenrichment.WorkLease{PersonID: id})
	require.NoError(t, err)
	require.Len(t, input.PublicProfileURLs, 1)
	assert.Equal(t, url, input.PublicProfileURLs[0].Value)
}
