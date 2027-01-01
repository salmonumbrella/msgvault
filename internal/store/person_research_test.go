package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
	const url = "https://profiles.example.com/alex"
	var cid int64
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`INSERT INTO person_enrichment_citations
		(person_id, citation_key, canonical_url, title, publisher, excerpt, retrieved_at)
		VALUES (?,?,?,'','','',CURRENT_TIMESTAMP) RETURNING id`), id, url, url).Scan(&cid))
	_, err = st.SavePersonResearchLinkContext(ctx, other.ID, cid)
	require.ErrorIs(t, err, ErrProfileValueNotFound)
	existing, err := st.AddPersonContactPointContext(ctx, id, PersonContactPointInput{AddressKind: ContactAddressURL, OriginalValue: "https://PROFILES.example.com/alex", Envelope: ValueEnvelopeInput{Source: ProvenanceUser}})
	require.NoError(t, err)
	_, err = st.SavePersonResearchLinkContext(ctx, id, cid)
	require.ErrorIs(t, err, ErrContactPointExists)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, id, existing.Envelope.ID, nil))
	point, err := st.SavePersonResearchLinkContext(ctx, id, cid)
	require.NoError(t, err)
	assert.Equal(t, ProvenanceUser, point.Envelope.Source)
	assert.Equal(t, new(fmt.Sprintf("person_enrichment_citation:%d", cid)), point.Envelope.SourceRef)
	assert.Equal(t, ContactAddressURL, point.AddressKind)
	assert.Equal(t, url, point.OriginalValue)
}

func TestTakeBackPersonResearch(t *testing.T) {
	ctx := t.Context()
	st, id, _ := newPersonFactProjectionStore(t)
	f := enrichmentResultWithTargets(t, st, id, AttributeSlugLocation, `"Test City"`, "employment", `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer"}`)
	out, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	require.Equal(t, personenrichment.ClaimApplied, out.Status)
	answer, err := st.TakeBackPersonResearchAttemptContext(ctx, id, f.attempt.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Location", "Role"}, answer.Removed)
	assert.Empty(t, answer.Kept)
	evidence, err := st.ListPersonFactEvidenceContext(ctx, id, personfacts.EvidenceFilter{Limit: 10})
	require.NoError(t, err)
	require.Len(t, evidence, 1)
	require.NoError(t, st.refreshPersonFactsForEvidenceContext(ctx, id, []int64{evidence[0].ID}, "other-run"))
	now := f.beginRefresh(t)
	f.result.JobID, f.result.RequestID = "second", "second"
	f.reseal(t)
	out, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimSuppressed, out.Status)
	page, err := f.repo.ListPersonResearchContext(ctx, id, 0, 2)
	require.NoError(t, err)
	require.Len(t, page, 2)
	assert.NotNil(t, page[1].Attempt.TakenBackAt)
	counters, err := f.repo.GetPersonEnrichmentRunCountersContext(ctx, f.attempt.RunID)
	require.NoError(t, err)
	assert.Equal(t, f.result.Cost.AmountMicros, counters.CostChargedUSDMicros)
	assert.Equal(t, new("owner_rejected"), page[0].Attempt.FailureClass)
	checkRefusedRefreshDue(t, f, now)
	assert.Equal(t, f.result.Cost.AmountMicros, requireAttemptActualCost(t, &page[0].Attempt))
	jobs, err := st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	assert.Empty(t, jobs)
	values, err := st.ListPersonAttributeValuesContext(ctx, id, PersonAttributeQuery{DefinitionSlug: AttributeSlugLocation})
	require.NoError(t, err)
	assert.Empty(t, values)

	f.nextResearch(t, "1", "4")
	f.result.ProviderPersonIDs[0].ID = "different"
	f.reseal(t)
	out, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	require.Equal(t, personenrichment.ClaimApplied, out.Status)
	jobs, err = st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	assert.Len(t, jobs, 1)
}

func (f *enrichmentResultFixture) nextResearch(t *testing.T, payload, request string) {
	t.Helper()
	f.now = f.now.Add(time.Hour)
	require.NoError(t, f.repo.PutPersonEnrichmentWorkContext(t.Context(), enrichment.PersonEnrichmentWorkInput{
		PersonID: f.person.ID, ProfileFingerprint: f.profile.Fingerprint,
		Trigger: personenrichment.Trigger{Kind: personenrichment.TriggerManual, Generation: "manual:" + request}, DueAt: f.now,
	}))
	now := f.beginLookup(t, payload, request)
	f.result.JobID = "job-" + request
	f.result.RequestID = "request-" + request
	f.result.Citations[0].RetrievedAt = now
	f.result.SourceAttempts[0].ObservedAt = now
	f.reseal(t)
}

func TestTakeBackSharedResearch(t *testing.T) {
	ctx := t.Context()
	st, id, _ := newPersonFactProjectionStore(t)
	f := enrichmentResultWithTarget(t, st, id, "employment", `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer"}`)
	first := f.attempt.ID
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	f.nextResearch(t, "1", "3")
	_, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	jobs, err := st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	values := policyFactValues(t, st, id)
	require.Len(t, values, 1)
	answer, err := st.TakeBackPersonResearchAttemptContext(ctx, id, first)
	require.NoError(t, err)
	assert.Empty(t, answer.Removed)
	assert.Empty(t, answer.Kept)
	assert.Equal(t, int64(1), enrichmentTableCount(t, st, "person_enrichment_provider_identities"))
	remaining := policyFactValues(t, st, id)
	require.Len(t, remaining, 1)
	assert.Equal(t, values[0].ID, remaining[0].ID)
	after, err := st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	require.Len(t, after, 1)
	assert.Equal(t, jobs[0].ID, after[0].ID)
	answer, err = st.TakeBackPersonResearchAttemptContext(ctx, id, f.attempt.ID)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Primary channel", "Role"}, answer.Removed)
	assert.Empty(t, policyFactValues(t, st, id))
	assert.Zero(t, enrichmentTableCount(t, st, "employments"))
	assert.Zero(t, enrichmentTableCount(t, st, "person_enrichment_provider_identities"))
}

func TestTakeBackKeepsOwnerEdits(t *testing.T) {
	t.Run("retitled", func(t *testing.T) {
		testKeepsOwnerEdits(t, func(job *Employment) { job.Title = new("Owner edit") })
	})
	t.Run("no longer current", func(t *testing.T) {
		testKeepsOwnerEdits(t, func(job *Employment) { job.IsCurrent = false })
	})
}

func testKeepsOwnerEdits(t *testing.T, edit func(*Employment)) {
	t.Helper()
	ctx := t.Context()
	st, id, _ := newPersonFactProjectionStore(t)
	f := enrichmentResultWithTarget(t, st, id, "employment", `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer"}`)
	f.result.Claims = append(f.result.Claims, enrichmentPublicClaim(f.result.Claims[1].Target, `{"organization":{"name":"Other Company","domain":"other.example"},"title":"Writer"}`, 900))
	f.reseal(t)
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	first := f.attempt.ID
	// A weak repeat lookup cannot independently justify keeping the other job.
	f.nextResearch(t, "1", "3")
	for i := range f.result.Claims {
		f.result.Claims[i].Evidence[0].Authority = personfacts.AuthorityAggregator
	}
	f.reseal(t)
	_, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	jobs, err := st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	require.Len(t, jobs, 2)
	job := jobs[0]
	edit(&job)
	_, err = st.UpdateEmploymentContext(ctx, job.ID, job.Revision, EmploymentInput{
		PersonID: id, OrganizationID: job.OrganizationID, Title: job.Title,
		Source: job.Source, SourceRef: job.SourceRef, IsCurrent: &job.IsCurrent,
	})
	require.NoError(t, err)
	values := policyFactValues(t, st, id)
	require.Len(t, values, 1)
	_, err = st.SetPersonAttributeValueContext(ctx, PersonAttributeValueInput{
		PersonID: id, DefinitionSlug: AttributeSlugPrimaryChannel, Source: ProvenanceUser, Actor: new("owner"),
		Value: AttributeValue{Type: AttributeValueText, Text: new("email")}, ExpectedValueID: &values[0].ID,
	})
	require.NoError(t, err)
	before, err := st.GetPersonContext(ctx, id)
	require.NoError(t, err)
	work, err := f.repo.ListPersonEnrichmentWorkContext(ctx, enrichment.PersonEnrichmentWorkFilter{PersonID: id, Limit: 10})
	require.NoError(t, err)
	answer, err := st.TakeBackPersonResearchAttemptContext(ctx, id, first)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"Primary channel", "Role"}, answer.Kept)
	assert.Equal(t, []string{"Role"}, answer.Removed)
	after, err := st.GetPersonContext(ctx, id)
	require.NoError(t, err)
	assert.Equal(t, before.Revision, after.Revision)
	remaining, err := f.repo.ListPersonEnrichmentWorkContext(ctx, enrichment.PersonEnrichmentWorkFilter{PersonID: id, Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, work, remaining)
	jobs, err = st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, job.ID, jobs[0].ID)
	assert.Equal(t, job.Title, jobs[0].Title)
	assert.Equal(t, job.IsCurrent, jobs[0].IsCurrent)
	require.NoError(t, st.DeleteEmploymentContext(ctx, jobs[0].ID, jobs[0].Revision))
	replay, err := st.TakeBackPersonResearchAttemptContext(ctx, id, first)
	require.NoError(t, err)
	assert.Equal(t, answer, replay)
}

func TestTakeBackPrimaryEmployment(t *testing.T) {
	ctx := t.Context()
	st, id, _ := newPersonFactProjectionStore(t)
	f := enrichmentResultWithTarget(t, st, id, "employment", `{"organization":{"name":"Example Company","domain":"company.example"},"title":"Engineer"}`)
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	jobs, err := st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	job := &jobs[0]
	input := EmploymentInput{PersonID: id, OrganizationID: job.OrganizationID, Title: new("Writer"),
		Source: ProvenanceVCardImport, SourceRef: new("card:fixture"), IsCurrent: new(true), IsPrimary: new(false)}
	imported, err := st.AddEmploymentContext(ctx, input)
	require.NoError(t, err)
	if job.IsPrimary {
		job, err = st.UpdateEmploymentContext(ctx, job.ID, job.Revision, EmploymentInput{
			PersonID: id, OrganizationID: job.OrganizationID, Title: job.Title, IsCurrent: &job.IsCurrent,
			IsPrimary: new(false), Source: job.Source, SourceRef: job.SourceRef, Confidence: job.Confidence})
		require.NoError(t, err)
	}
	input.IsPrimary = new(true)
	_, err = st.UpdateEmploymentContext(ctx, imported.ID, imported.Revision, input)
	require.NoError(t, err)
	_, err = st.SetPrimaryEmploymentContext(ctx, job.ID, job.Revision)
	require.NoError(t, err)
	answer, err := st.TakeBackPersonResearchAttemptContext(ctx, id, f.attempt.ID)
	require.NoError(t, err)
	assert.Contains(t, answer.Removed, "Role")
	assert.Empty(t, answer.Kept)
	jobs, err = st.ListEmploymentsContext(ctx, EmploymentFilter{PersonID: id})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, imported.ID, jobs[0].ID)
	assert.Equal(t, input.Source, jobs[0].Source)
	assert.Equal(t, input.SourceRef, jobs[0].SourceRef)
}

func TestTakeBackBeforeCommit(t *testing.T) {
	ctx := t.Context()
	f := newEnrichmentResultFixture(t)
	first := f.attempt.ID
	_, err := f.store.TakeBackPersonResearchAttemptContext(ctx, f.person.ID, first)
	require.ErrorIs(t, err, enrichment.ErrResearchInProgress)
	_, err = f.store.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	f.nextResearch(t, "1", "3")
	prepared, err := f.store.preparePersonEnrichmentCommit(ctx, f.commit)
	require.NoError(t, err)
	_, err = f.store.TakeBackPersonResearchAttemptContext(ctx, f.person.ID, first)
	require.NoError(t, err)
	out, err := f.store.commitPreparedPersonEnrichmentResult(ctx, prepared)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimSuppressed, out.Status)
}

func TestTakeBackWithoutProviderID(t *testing.T) {
	ctx := t.Context()
	f := newEnrichmentResultFixture(t)
	f.result.ProviderPersonIDs = nil
	f.reseal(t)
	_, err := f.store.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	_, err = f.store.TakeBackPersonResearchAttemptContext(ctx, f.person.ID, f.attempt.ID)
	require.NoError(t, err)
	f.nextResearch(t, "1", "3")
	out, err := f.store.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimSuppressed, out.Status)
	f.nextResearch(t, "2", "4")
	out, err = f.store.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimApplied, out.Status)
}

func TestTakeBackSharedPageAndMerge(t *testing.T) {
	ctx := t.Context()
	f := newEnrichmentResultFixture(t)
	st := f.store
	first := f.attempt.ID
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	pid, err := st.EnsureParticipant("second@example.com", "Second", "example.com")
	require.NoError(t, err)
	other, _, err := st.CreatePersonFromParticipantContext(ctx, pid)
	require.NoError(t, err)
	_, err = st.SetPersonTrackingContext(ctx, other.ID, true)
	require.NoError(t, err)
	_, err = st.TakeBackPersonResearchAttemptContext(ctx, other.ID, first)
	require.ErrorIs(t, err, ErrProfileValueNotFound)
	firstID, absorbed := f.result.ProviderPersonIDs[0].ID, f.person
	f.person = other
	f.result.ProviderPersonIDs[0].ID = "second-person"
	f.nextResearch(t, "1", "3")
	out, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	require.Equal(t, personenrichment.ClaimApplied, out.Status)
	answer, err := st.TakeBackPersonResearchAttemptContext(ctx, absorbed.ID, first)
	require.NoError(t, err)
	require.Len(t, policyFactValues(t, st, other.ID), 1)
	f.nextResearch(t, "1", "4")
	out, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	require.Equal(t, personenrichment.ClaimApplied, out.Status)
	survivor, err := st.GetPersonContext(ctx, other.ID)
	require.NoError(t, err)
	merged, err := st.MergePersonsContext(ctx, PersonMergeRequest{
		SurvivorID: other.ID, AbsorbedID: absorbed.ID,
		ExpectedSurvivorRevision: survivor.Revision, ExpectedAbsorbedRevision: absorbed.Revision,
		Actor: "owner", IdempotencyKey: "research-merge",
	})
	require.NoError(t, err)
	checkMergedResearchDue(t, f, merged.Person.Revision, absorbed.Revision)
	replay, err := st.TakeBackPersonResearchAttemptContext(ctx, other.ID, first)
	require.NoError(t, err)
	assert.Equal(t, answer, replay)
	f.result.ProviderPersonIDs[0].ID = firstID
	f.nextResearch(t, "1", "5")
	out, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimSuppressed, out.Status)
	split, err := st.SplitPersonMergeContext(ctx, PersonSplitRequest{
		SourcePersonID: other.ID, MergeID: merged.Merge.ID, ParticipantIDs: absorbed.ParticipantIDs,
		ExpectedSourceRevision: merged.Person.Revision, Actor: "owner", IdempotencyKey: "research-split",
	})
	require.NoError(t, err)
	f.person = &split.NewPerson
	f.nextResearch(t, "1", "6")
	out, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimSuppressed, out.Status)
	f.person = other
	f.nextResearch(t, "1", "7")
	out, err = st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	assert.Equal(t, personenrichment.ClaimApplied, out.Status)
}

func TestTakeBackIneligibleAttribute(t *testing.T) {
	ctx := t.Context()
	f := newEnrichmentResultFixture(t)
	st := f.store
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	def, err := st.GetAttributeDefinitionBySlugContext(ctx, AttributeObjectPerson, AttributeSlugPrimaryChannel)
	require.NoError(t, err)
	_, err = st.UpdateAttributeDefinitionContext(ctx, def.ID, def.Revision, AttributeDefinitionUpdate{IsActive: new(false)})
	require.NoError(t, err)
	answer, err := st.TakeBackPersonResearchAttemptContext(ctx, f.person.ID, f.attempt.ID)
	require.NoError(t, err)
	assert.Contains(t, answer.Removed, "Primary channel")
	assert.Empty(t, policyFactValues(t, st, f.person.ID))
}

func TestTakeBackBindingWithoutRecordedID(t *testing.T) {
	t.Run("forward", func(t *testing.T) { testBindingWithoutRecordedID(t, false) })
	t.Run("clock rollback", func(t *testing.T) { testBindingWithoutRecordedID(t, true) })
}

func bindingWithoutRecordedID(t *testing.T) *enrichmentResultFixture {
	t.Helper()
	ctx := t.Context()
	f := newEnrichmentResultFixture(t)
	st := f.store
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	// Simulate a binding created before attempts recorded their returned IDs.
	_, err = st.DB().ExecContext(ctx, st.Rebind(`DELETE FROM person_enrichment_attempt_identities WHERE attempt_id=?`), f.attempt.ID)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE person_enrichment_attempts SET generated_schema=FALSE, generated_schema_hash=NULL WHERE id=?`), f.attempt.ID)
	require.NoError(t, err)
	return f
}

func testBindingWithoutRecordedID(t *testing.T, rollback bool) {
	t.Helper()
	ctx := t.Context()
	f := bindingWithoutRecordedID(t)
	st := f.store
	old := f.result.ProviderPersonIDs[0]
	if rollback {
		f.now = f.now.Add(-2 * f.profile.RefreshInterval)
	}
	f.result.ProviderPersonIDs = append(f.result.ProviderPersonIDs, personenrichment.ProviderPersonID{ID: "new-id", Confidence: 975})
	f.nextResearch(t, "1", "3")
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	require.Equal(t, int64(2), enrichmentTableCount(t, st, "person_enrichment_provider_identities"))
	_, err = st.TakeBackPersonResearchAttemptContext(ctx, f.person.ID, f.attempt.ID)
	require.NoError(t, err)
	require.Equal(t, int64(1), enrichmentTableCount(t, st, "person_enrichment_provider_identities"))
	var remaining string
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT provider_person_id FROM person_enrichment_provider_identities").Scan(&remaining))
	assert.Equal(t, old.ID, remaining)
}

func TestTakeBackRestoresEarlierFact(t *testing.T) {
	ctx := t.Context()
	st, id, targets := newPersonFactProjectionStore(t)
	claim := personFactProjectionClaim(id, targets[AttributeSlugPrimaryChannel], `"chat"`, "mail")
	claim.Confidence.ReportedScore = 0
	saveResearchMail(t, st, id, claim, "I prefer chat for project discussions.")
	require.Len(t, policyFactValues(t, st, id), 1)
	f := enrichmentResultWithTargets(t, st, id, AttributeSlugPrimaryChannel, `"email"`, AttributeSlugAskMeAbout, `"sailing"`)
	f.result.Claims[0].Evidence[0].Directness = personfacts.DirectSelf
	f.reseal(t)
	_, err := st.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	before := policyFactValues(t, st, id)
	require.Len(t, before, 1)
	require.Equal(t, new("email"), before[0].Value.Text)
	_, err = st.TakeBackPersonResearchAttemptContext(ctx, id, f.attempt.ID)
	require.NoError(t, err)
	after := policyFactValues(t, st, id)
	require.Len(t, after, 1)
	assert.Equal(t, new("chat"), after[0].Value.Text)
}

func saveResearchMail(t *testing.T, st *Store, id int64, claim personfacts.ProposedClaim, excerpt string) {
	t.Helper()
	mail := &claim.Evidence[0]
	mail.SourceClass, mail.SourceURL, mail.SourceRef = personfacts.EvidenceArchive, "", "message:mail-preference"
	mail.Authority = personfacts.AuthorityOrdinary
	mail.Excerpt = excerpt
	mail.ContentSHA256 = strings.Repeat("b", 64)
	mail.SpanStart, mail.SpanEnd = new(int64(0)), new(int64(len(mail.Excerpt)))

	aligner := projectionAlignerFunc(func(context.Context, personfacts.EvidenceInput) (personfacts.AlignmentResult, error) {
		return personfacts.AlignmentResult{Accepted: true, SourceVersion: mail.SourceVersion, ContentSHA256: mail.ContentSHA256}, nil
	})
	_, err := st.ApplyPersonFactGenerationContext(t.Context(), personFactProjectionInput(id, "mail", []personfacts.ProposedClaim{claim}, nil), aligner)
	require.NoError(t, err)
}

func TestTakeBackPreservesAgedMail(t *testing.T) {
	for _, archived := range []bool{false, true} {
		t.Run(fmt.Sprintf("archived=%t", archived), func(t *testing.T) {
			ctx := t.Context()
			st, id, _ := newPersonFactProjectionStore(t)
			claim := personFactProjectionClaim(id, projectionTargetBySlug(t, st, AttributeSlugLocation), `"Test City"`, "mail")
			// Exactly 750 when saved, below threshold once the freshness bonus falls.
			claim.Evidence[0].Directness = personfacts.DirectOther
			claim.Confidence.ReportedScore = 500
			saveResearchMail(t, st, id, claim, "Test User lives in Test City.")
			cities := func() []PersonAttributeValue {
				values, err := st.ListPersonAttributeValuesContext(ctx, id, PersonAttributeQuery{DefinitionSlug: AttributeSlugLocation})
				require.NoError(t, err)
				require.Len(t, values, 1)
				return values
			}
			saved := cities()[0]
			f := enrichmentResultWithTargets(t, st, id, AttributeSlugLocation, `"Test City"`, AttributeSlugAskMeAbout, `"sailing"`)
			f.result.Claims = f.result.Claims[:1]
			f.reseal(t)
			_, err := st.CommitEnrichmentClaims(ctx, f.commit)
			require.NoError(t, err)
			if archived {
				def, err := st.GetAttributeDefinitionBySlugContext(ctx, AttributeObjectPerson, AttributeSlugLocation)
				require.NoError(t, err)
				_, err = st.UpdateAttributeDefinitionContext(ctx, def.ID, def.Revision, AttributeDefinitionUpdate{IsActive: new(false)})
				require.NoError(t, err)
			}
			answer, err := st.TakeBackPersonResearchAttemptContext(ctx, id, f.attempt.ID)
			require.NoError(t, err)
			assert.Empty(t, answer.Removed)
			assert.Empty(t, answer.Kept)
			assert.Equal(t, saved.ID, cities()[0].ID)
		})
	}
}

func checkMergedResearchDue(t *testing.T, f *enrichmentResultFixture, revision, absorbedRevision int64) {
	t.Helper()
	ctx := t.Context()
	require.Equal(t, absorbedRevision, revision)
	now := f.now.Add(f.profile.RefreshInterval)
	lease, err := f.repo.ClaimWork(ctx, personenrichment.ClaimOptions{
		RunID: f.attempt.RunID, Owner: "merge-worker", ProviderName: f.profile.Name,
		ProfileFingerprint: f.profile.Fingerprint, Now: now, LeaseDuration: time.Minute,
	})
	require.NoError(t, err)
	require.NotNil(t, lease)
	require.NoError(t, f.repo.ReleaseWork(ctx, lease.Token, personenrichment.WorkRelease{Outcome: "complete"}))
	count, err := f.repo.EnqueueDuePersonEnrichmentContext(ctx, now, 10, []string{f.profile.Fingerprint})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func checkRefusedRefreshDue(t *testing.T, f *enrichmentResultFixture, now time.Time) {
	t.Helper()
	ctx := t.Context()
	count, err := f.repo.EnqueueDuePersonEnrichmentContext(ctx, now, 10, []string{f.profile.Fingerprint})
	require.NoError(t, err)
	assert.Zero(t, count)
	count, err = f.repo.EnqueueDuePersonEnrichmentContext(ctx, now.Add(f.profile.RefreshInterval), 10, []string{f.profile.Fingerprint})
	require.NoError(t, err)
	assert.Equal(t, 1, count)
}

func TestTakeBackDeletion(t *testing.T) {
	ctx := t.Context()
	f := newEnrichmentResultFixture(t)
	_, err := f.store.CommitEnrichmentClaims(ctx, f.commit)
	require.NoError(t, err)
	_, err = f.store.TakeBackPersonResearchAttemptContext(ctx, f.person.ID, f.attempt.ID)
	require.NoError(t, err)
	require.NoError(t, f.store.DeletePersonContext(ctx, f.person.ID, f.person.Revision))
	returned, err := f.commit.VerifiedReturnedIdentifierDigests()
	require.NoError(t, err)
	require.NotEmpty(t, returned)
	for _, digest := range returned {
		found, err := f.repo.HasPersonEnrichmentSuppressionContext(ctx, deletionSuppressionLookup(deletionSuppressionInput(digest)))
		require.NoError(t, err)
		assert.False(t, found, "%s", digest.IdentifierClass)
	}
}
