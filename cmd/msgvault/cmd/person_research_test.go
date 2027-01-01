package cmd

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/personfacts"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/testutil/enrichmenttest"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestGetPersonResearch(t *testing.T) {
	t.Parallel()
	f := storetest.New(t)
	st := f.Store
	cfg := &config.Config{Server: config.ServerConfig{APIPort: 8080, APIKey: "research-test-key"}}
	cfg.People.Enrichment.Enabled = true
	srv := api.NewServer(cfg, &storeAPIAdapter{store: st, config: cfg}, nil, slog.Default())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	router := srv.Router()
	ctx := t.Context()
	person := enrichmenttest.Person(t, f, "alex@example.com")
	const url = "https://profiles.example.com/alex"
	runID, slug := runCitedLookup(t, f, person.ID, url)
	path := fmt.Sprintf("/api/v1/people/%d/research", person.ID)
	owner := map[string]string{"X-Api-Key": cfg.Server.APIKey}
	read := func() enrichment.PersonResearchAttempt {
		t.Helper()
		response := apitest.DoRequest(t, router, http.MethodGet, path+"?limit=20", nil, owner)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var body directory.PersonResearchResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		assert.True(t, body.EnrichmentEnabled)
		require.Len(t, body.Attempts, 1)
		got := body.Attempts[0]
		assert.Equal(t, runID, got.Attempt.RunID)
		assert.Equal(t, person.ID, got.Attempt.PersonID)
		require.Len(t, got.Findings, 1)
		require.Len(t, got.Citations, 1)
		assert.Equal(t, url, got.Citations[0].CanonicalURL)
		assert.Equal(t, []int64{got.Citations[0].ID}, got.Findings[0].CitationIDs)
		assert.Equal(t, "Synthetic schedule fact", got.Findings[0].Value)
		assert.Equal(t, []enrichment.PersonResearchSource{{CanonicalURL: url, Outcome: "cited"}}, got.Sources)
		return got
	}
	assert.True(t, read().Findings[0].StillCurrent)
	current, err := st.ListPersonAttributeValuesContext(ctx, person.ID, store.PersonAttributeQuery{DefinitionSlug: slug})
	require.NoError(t, err)
	require.Len(t, current, 1)
	_, err = st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
		PersonID: person.ID, DefinitionSlug: slug, Source: store.ProvenanceUser, Actor: new("owner"),
		Value: store.AttributeValue{Type: store.AttributeValueText, Text: new("Lisbon")}, ExpectedValueID: &current[0].ID,
	})
	require.NoError(t, err)
	assert.False(t, read().Findings[0].StillCurrent)
	assert.Equal(t, http.StatusUnauthorized, apitest.DoRequest(t, router, http.MethodGet, path, nil, nil).Code)
	for _, query := range []string{"?limit=201", "?before_id=-1", "?before_id=", "?before_id=&before_id=2"} {
		assert.Equal(t, http.StatusBadRequest, apitest.DoRequest(t, router, http.MethodGet, path+query, nil, owner).Code)
	}
}

func runCitedLookup(t *testing.T, f *storetest.Fixture, personID int64, url string) (int64, string) {
	t.Helper()
	st := f.Store
	provider, profile, target := enrichmenttest.WorkerProfile(t, f, "research", "RESEARCH_KEY")
	run := enrichmenttest.StartRun(t, st, profile, personID)
	now := time.Now().UTC()
	factory := func(personenrichment.ProviderConfig, string) (personenrichment.Provider, error) {
		return &enrichmenttest.Provider{StartFunc: func(_ context.Context, request personenrichment.Request) (personenrichment.Attempt, error) {
			result := enrichmenttest.Result(t, request, target, "research-request", "")
			result.Citations = []personenrichment.Citation{{Key: "profile", URL: url, RetrievedAt: now}}
			result.SourceAttempts = []personenrichment.SourceAttempt{{URL: url, Outcome: "cited", ObservedAt: now}}
			result.Claims[0].Evidence = []personfacts.EvidenceInput{{
				SourceClass: personfacts.EvidencePublic, SourceRef: "profile",
				Directness: personfacts.DirectOther, Authority: personfacts.AuthorityAuthoritative,
			}}
			return personenrichment.Attempt{
				State: personenrichment.AttemptComplete, RequestID: result.RequestID, AdapterVersion: result.AdapterVersion,
				SchemaVersion: result.SchemaVersion, ProgramFingerprint: enrichmenttest.ProgramFingerprint(t), Result: &result,
			}, nil
		}}, nil
	}
	worker := enrichmenttest.Worker(t, st, now, map[string]personenrichment.ProviderFactory{provider.Name: factory},
		map[string]personenrichment.ProviderConfig{provider.Name: provider}, func(string) (string, bool) { return "synthetic", true })
	processed, err := worker.RunOnce(t.Context(), run.ID)
	require.NoError(t, err)
	require.True(t, processed)
	return run.ID, target.Slug
}
