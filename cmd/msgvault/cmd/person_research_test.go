package cmd

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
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
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/scheduler/daemonjobs"
	"go.kenn.io/msgvault/internal/scheduler/enrichmentjob"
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
	person := enrichmenttest.Person(t, f, "alex@example.com")
	profile := enrichmenttest.Profile(t)
	run := enrichmenttest.StartRun(t, st, profile, person.ID)
	attempt := enrichmenttest.Attempt(t, st, profile, run.ID, person, time.Now().UTC(), "research-worker", "a")
	path := fmt.Sprintf("/api/v1/people/%d/research", person.ID)
	owner := map[string]string{"X-Api-Key": cfg.Server.APIKey}
	read := func(query string) directory.PersonResearchResponse {
		t.Helper()
		response := apitest.DoRequest(t, router, http.MethodGet, path+query, nil, owner)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var body directory.PersonResearchResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
		return body
	}
	pending := fmt.Sprintf("%s/attempts/%d/take-back", path, attempt.ID)
	response := apitest.DoRequest(t, router, http.MethodPost, pending, nil, owner)
	assert.Equal(t, http.StatusConflict, response.Code)
	assert.Contains(t, response.Body.String(), "research_in_progress")
	body := read("?limit=1")
	assert.True(t, body.EnrichmentEnabled)
	require.Len(t, body.Attempts, 1)
	assert.Equal(t, run.ID, body.Attempts[0].Attempt.RunID)
	assert.Equal(t, person.ID, body.Attempts[0].Attempt.PersonID)
	assert.Empty(t, read(fmt.Sprintf("?before_id=%d", attempt.ID)).Attempts)
	assert.Equal(t, http.StatusUnauthorized, apitest.DoRequest(t, router, http.MethodGet, path, nil, nil).Code)
	for _, query := range []string{"?limit=201", "?limit=%ZZ", "?before_id=-1", "?before_id="} {
		assert.Equal(t, http.StatusBadRequest, apitest.DoRequest(t, router, http.MethodGet, path+query, nil, owner).Code)
	}
}

func researchProvider(t *testing.T, f *storetest.Fixture, reply func(http.ResponseWriter, string)) (personenrichment.ProviderConfig, *http.Client) {
	t.Helper()
	provider, _, _ := enrichmenttest.WorkerProfile(t, f, "local", "TEST_RESEARCH_KEY")
	fixture, err := os.ReadFile("../../../internal/personenrichment/testdata/exa_people_success.json")
	require.NoError(t, err)
	result := string(fixture)
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		reply(w, result)
	}))
	t.Cleanup(fake.Close)
	provider.Endpoint = fake.URL + "/search"
	return provider, fake.Client()
}

func researchServer(t *testing.T, f *storetest.Fixture, gate api.OperationGate, provider personenrichment.ProviderConfig) (*storeAPIAdapter, http.Handler, map[string]string) {
	t.Helper()
	cfg := enrichmenttest.Config(t)
	cfg.HomeDir = cfg.Data.DataDir
	cfg.Server = config.ServerConfig{APIPort: 8080, APIKey: "research-test-key"}
	cfg.People.Enrichment = personenrichment.Config{Enabled: true, SuppressionKeyEnv: "TEST_RESEARCH_SUPPRESSION", Providers: []personenrichment.ProviderConfig{provider}}
	cfg.People.Enrichment.ApplyDefaults()
	t.Setenv(cfg.People.Enrichment.SuppressionKeyEnv, strings.Repeat("s", 32))
	t.Setenv(provider.APIKeyEnv, "local-test")
	adapter := &storeAPIAdapter{store: f.Store, config: cfg}
	srv := api.NewServerWithOptions(api.ServerOptions{Config: cfg, Store: adapter, Logger: slog.Default(), OperationGate: gate})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	return adapter, srv.Router(), map[string]string{"X-Api-Key": cfg.Server.APIKey}
}

func TestStartPersonResearch(t *testing.T) {
	for _, mode := range []string{"manual", "queued rejection"} {
		t.Run(mode, func(t *testing.T) { testStartPersonResearch(t, mode) })
	}
}

func testStartPersonResearch(t *testing.T, mode string) {
	t.Helper()
	ctx := t.Context()
	f := storetest.New(t)
	person := enrichmenttest.Person(t, f, "alex@example.com")
	entered, release := make(chan struct{}), make(chan struct{})
	signal := sync.OnceFunc(func() { close(entered) })
	unblock := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	provider, client := researchProvider(t, f, func(w http.ResponseWriter, result string) {
		n := calls.Add(1)
		if mode == "manual" && n == 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		signal()
		<-release
		if mode == "queued rejection" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		result = strings.NewReplacer("Test User", "Schedule Person", "Example Labs", "Synthetic Schedule Company").Replace(result)
		_, _ = w.Write([]byte(result))
	})
	original := http.DefaultTransport
	http.DefaultTransport = client.Transport
	t.Cleanup(func() { http.DefaultTransport = original })
	gate := api.NewSerialOperationGate()
	adapter, router, owner := researchServer(t, f, gate, provider)
	cfg := adapter.config
	sched := scheduler.New(nil).WithWorkTracker(daemonjobs.Label(gate, "research")).WithYieldPollInterval(time.Millisecond)
	started := make(chan context.Context, 4)
	sched.WithRunWrapper(func(run func(context.Context) error) func(context.Context) error {
		return func(ctx context.Context) error { started <- ctx; return run(ctx) }
	})
	t.Cleanup(func() { <-sched.Stop().Done() })
	t.Cleanup(unblock)
	runner, err := enrichmentjob.Register(ctx, sched, f.Store, cfg.People.Enrichment, enrichmentjob.CredentialsForConfig(cfg))
	require.NoError(t, err)
	fingerprint := runner.ActiveProfileFingerprints[0]
	path := fmt.Sprintf("/api/v1/people/%d", person.ID)
	start := path + "/research/runs"
	body := func(fp, key string) string {
		return fmt.Sprintf(`{"profile_fingerprint":%q,"idempotency_key":%q}`, fp, key)
	}
	post := func(url, data string) *httptest.ResponseRecorder {
		return apitest.DoRequest(t, router, http.MethodPost, url, []byte(data), owner)
	}
	refuse := func(url, data string, status int, code string) {
		t.Helper()
		rr := post(url, data)
		require.Equal(t, status, rr.Code, rr.Body.String())
		assert.Contains(t, rr.Body.String(), code)
	}
	data := body(fingerprint, "lookup")
	refuse(start, data, 409, "research_disabled")
	adapter.research = runner
	refuse(start, "{", 400, "")
	refuse(start, body(fingerprint, " "), 400, "bad_request")
	key := strings.Repeat("é", 64)
	refuse(start, body(fingerprint, " "+key+" "), 409, "research_not_tracked")
	refuse(start, body(fingerprint, key+"x"), 400, "bad_request")
	refuse(start, body("invalid", "lookup"), 422, "invalid_profile")
	refuse(start, body(strings.Repeat("b", 64), "lookup"), 422, "invalid_profile")
	refuse("/api/v1/people/999999/research/runs", data, 404, "")
	_, err = f.Store.SetPersonTrackingContext(ctx, person.ID, true)
	require.NoError(t, err)
	refuse(start, data, 409, "research_not_consented")
	_, _, err = runner.Store.GrantPersonEnrichmentConsent(ctx, fingerprint, "test")
	require.NoError(t, err)
	var first *httptest.ResponseRecorder
	var run directory.StartPersonResearchResponse
	if mode == "queued rejection" {
		first = post(start, data)
		require.Equal(t, 202, first.Code, first.Body.String())
	} else {
		rejected := post(start, body(fingerprint, "rejected"))
		require.Equal(t, 202, rejected.Code, rejected.Body.String())
		rejectedJob := <-started
		<-rejectedJob.Done()
		reason, err := runner.Store.EnrichmentPauseReason(ctx, fingerprint, time.Now().Add(-time.Hour))
		require.NoError(t, err)
		require.Equal(t, personenrichment.FailureCredentialRejected, reason)
		replies := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			go func() { replies <- post(start, data) }()
		}
		first = <-replies
		require.Equal(t, 202, first.Code, first.Body.String())
		require.NoError(t, json.Unmarshal(first.Body.Bytes(), &run))
		require.Positive(t, run.RunID)
		other := <-replies
		require.Equal(t, 202, other.Code, other.Body.String())
		assert.JSONEq(t, first.Body.String(), other.Body.String())
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		history, err := runner.Store.ListPersonResearchContext(ctx, person.ID, 0, 10)
		require.NoError(t, err)
		require.FailNow(t, "provider never called", "%+v", history)
	}
	job := <-started
	replay := post(start, data)
	require.Equal(t, 202, replay.Code, replay.Body.String())
	assert.JSONEq(t, first.Body.String(), replay.Body.String())
	if mode == "queued rejection" {
		second := enrichmenttest.Person(t, f, "second@example.com")
		_, err = f.Store.SetPersonTrackingContext(ctx, second.ID, true)
		require.NoError(t, err)
		secondStart := fmt.Sprintf("/api/v1/people/%d/research/runs", second.ID)
		accepted := post(secondStart, body(fingerprint, "second"))
		require.Equal(t, 202, accepted.Code, accepted.Body.String())
		var queued directory.StartPersonResearchResponse
		require.NoError(t, json.Unmarshal(accepted.Body.Bytes(), &queued))
		require.Positive(t, queued.RunID)
		require.NoError(t, job.Err())
		unblock()
		<-job.Done()
		select {
		case next := <-started:
			<-next.Done()
		case <-time.After(5 * time.Second):
			require.FailNow(t, "queued job never started")
		}
		attempts, err := runner.Store.ListPersonResearchContext(ctx, second.ID, 0, 10)
		require.NoError(t, err)
		require.Len(t, attempts, 1)
		assert.Equal(t, queued.RunID, attempts[0].Attempt.RunID)
		assert.Equal(t, int32(2), calls.Load())
		return
	}
	unblock()
	<-job.Done()
	assert.Equal(t, int32(2), calls.Load())
	refuse(start, body(strings.Repeat("b", 64), "lookup"), 409, "idempotency_conflict")
	history := apitest.DoRequest(t, router, http.MethodGet, path+"/research", nil, owner)
	require.Equal(t, 200, history.Code)
	var page directory.PersonResearchResponse
	require.NoError(t, json.Unmarshal(history.Body.Bytes(), &page))
	require.Len(t, page.Attempts, 2)
	attempt := page.Attempts[0]
	assert.Equal(t, run.RunID, attempt.Attempt.RunID)
	require.Len(t, attempt.Citations, 1, history.Body.String())
	citation := attempt.Citations[0]
	link := fmt.Sprintf("%s/research/citations/%d/link", path, citation.ID)
	_, _, err = runner.Store.StartManualPersonEnrichmentRunContext(ctx, person.ID, fingerprint, "pending", time.Now(), nil)
	require.NoError(t, err)
	refuse(start, body(fingerprint, "busy"), 409, "research_in_progress")
	adapter.research = nil
	assert.JSONEq(t, first.Body.String(), post(start, data).Body.String())
	refuse(path+"/research/citations/999999/link", "", 404, "")
	var unsupported int64
	require.NoError(t, f.Store.DB().QueryRowContext(ctx, f.Store.Rebind(`INSERT INTO person_enrichment_citations
		(person_id, citation_key, canonical_url, title, publisher, excerpt, retrieved_at)
		VALUES (?,'unsupported','ftp://example.com/page','','','',CURRENT_TIMESTAMP) RETURNING id`), person.ID).Scan(&unsupported))
	refuse(fmt.Sprintf("%s/research/citations/%d/link", path, unsupported), "", 422, "unsupported_url")
	saved := post(link, "")
	require.Equal(t, 201, saved.Code, saved.Body.String())
	var point store.PersonContactPoint
	require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &point))
	assert.Equal(t, person.ID, point.PersonID)
	assert.Equal(t, citation.CanonicalURL, point.OriginalValue)
	assert.Equal(t, new(fmt.Sprintf("person_enrichment_citation:%d", citation.ID)), point.Envelope.SourceRef)
	refuse(link, "", 409, "contact_point_exists")
}

type researchMailAligner struct{}

func (researchMailAligner) Align(_ context.Context, e personfacts.EvidenceInput) (personfacts.AlignmentResult, error) {
	return personfacts.AlignmentResult{Accepted: true, SourceVersion: e.SourceVersion, ContentSHA256: e.ContentSHA256}, nil
}

func TestTakeBackPersonResearchHTTP(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	participant := f.EnsureParticipant("alex@example.com", "Test User", "example.com")
	person, _, err := f.Store.CreatePersonFromParticipantContext(ctx, participant)
	require.NoError(t, err)
	_, err = f.Store.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressURL, OriginalValue: "https://profiles.example.test/test-user", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	_, err = f.Store.SetPersonTrackingContext(ctx, person.ID, true)
	require.NoError(t, err)
	var calls atomic.Int32
	provider, client := researchProvider(t, f, func(w http.ResponseWriter, reply string) {
		if calls.Add(1) == 3 {
			reply = strings.NewReplacer("person_test_42", "person_test_43", "Test City", "Other City").Replace(reply)
		}
		_, _ = w.Write([]byte(reply))
	})
	provider.AllowedIdentifiers = []personenrichment.IdentifierClass{personenrichment.IdentifierPublicProfileURL}
	provider.TargetKeys = append(provider.TargetKeys, "system:employment")
	factory := func(config personenrichment.ProviderConfig, key string) (personenrichment.Provider, error) {
		exa, err := personenrichment.NewExaProvider(config, key, client)
		if err != nil {
			return nil, err
		}
		return &enrichmenttest.Provider{StartFunc: func(ctx context.Context, req personenrichment.Request) (personenrichment.Attempt, error) {
			a, err := exa.Start(ctx, req)
			if err == nil {
				// Exa's aggregator evidence alone falls below the projection threshold.
				for _, claim := range a.Result.Claims {
					if claim.Target.Kind != personfacts.TargetEmployment && calls.Load() != 3 {
						continue
					}
					claim.Evidence[0].Authority = personfacts.AuthorityAuthoritative
					claim.Evidence[0].Directness = personfacts.DirectOther
				}
			}
			return a, err
		}}, nil
	}
	repo := enrichment.New(f.Store)
	catalog, err := f.Store.BuildPersonFactCatalogContext(ctx, true)
	require.NoError(t, err)
	profile, err := repo.ResolvePersonEnrichmentProfile(ctx, provider, catalog)
	require.NoError(t, err)
	_, err = repo.EnsurePersonEnrichmentProfile(ctx, profile)
	require.NoError(t, err)
	_, _, err = repo.GrantPersonEnrichmentConsent(ctx, profile.Fingerprint, "test")
	require.NoError(t, err)
	_, router, owner := researchServer(t, f, nil, provider)
	path := fmt.Sprintf("/api/v1/people/%d", person.ID)
	post := func(url string) *httptest.ResponseRecorder {
		return apitest.DoRequest(t, router, http.MethodPost, url, nil, owner)
	}
	lookup := func(key string) directory.PersonResearchResponse {
		t.Helper()
		run, _, err := repo.StartManualPersonEnrichmentRunContext(ctx, person.ID, profile.Fingerprint, key, time.Now(), nil)
		require.NoError(t, err)
		worker := enrichmenttest.Worker(t, f.Store, time.Now(),
			map[string]personenrichment.ProviderFactory{provider.Name: factory},
			map[string]personenrichment.ProviderConfig{provider.Name: provider},
			func(string) (string, bool) { return "local-test", true })
		processed, err := worker.RunOnce(ctx, run.ID)
		require.NoError(t, err)
		require.True(t, processed)
		require.NoError(t, repo.CompleteRun(ctx, run.ID, personenrichment.RunCompletion{CompletedAt: time.Now()}))
		history := apitest.DoRequest(t, router, http.MethodGet, path+"/research", nil, owner)
		require.Equal(t, 200, history.Code)
		var page directory.PersonResearchResponse
		require.NoError(t, json.Unmarshal(history.Body.Bytes(), &page))
		require.NotEmpty(t, page.Attempts)
		return page
	}
	cities := func() []store.PersonAttributeValue {
		values, err := f.Store.ListPersonAttributeValuesContext(ctx, person.ID, store.PersonAttributeQuery{DefinitionSlug: store.AttributeSlugLocation})
		require.NoError(t, err)
		return values
	}
	// Mail scores 700. Only corroboration from the first lookup gets it to 750.
	now := time.Now().UTC()
	var location personfacts.TargetDescriptor
	for _, target := range catalog.Targets {
		if target.Slug == store.AttributeSlugLocation {
			location = target
		}
	}
	const excerpt = "I live in Test City."
	_, err = f.Store.ApplyPersonFactGenerationContext(ctx, personfacts.GenerationInput{
		PersonID: person.ID, SourceCursors: []personfacts.SourceCursor{{Lane: "mail", Start: "a", End: "b"}},
		ProgramID: "fixture", ProgramVersion: "v1", ProgramFingerprint: strings.Repeat("a", 64), CatalogFingerprint: "fixture",
		Provider: "fixture", ProviderVersion: "v1", Model: "fixture", ModelVersion: "v1", ResolvedAt: now,
		Policy: personfacts.PolicyContext{ProviderPolicyFingerprint: "fixture"},
		Claims: []personfacts.ProposedClaim{{
			Target: location, Relation: personfacts.RelationSupport, SubmittedValue: []byte(`"Test City"`), Origin: personfacts.OriginExtraction,
			Evidence: []personfacts.EvidenceInput{{
				PersonID: person.ID, SubjectPersonID: &person.ID, SubjectRef: "synthetic", IdentityScore: 990,
				SourceClass: personfacts.EvidenceArchive, Directness: personfacts.DirectOther, Authority: personfacts.AuthorityOrdinary,
				SourceRef: "message:location", SourceVersion: "v1", EventTime: now, RecordedTime: now,
				Excerpt: excerpt, ContentSHA256: strings.Repeat("b", 64), SpanStart: new(int64(0)), SpanEnd: new(int64(len(excerpt))),
			}},
		}},
	}, researchMailAligner{})
	require.NoError(t, err)
	require.Empty(t, cities())
	page := lookup("first")
	attempt := page.Attempts[0].Attempt
	require.Equal(t, "succeeded", attempt.State)
	jobs, err := f.Store.ListEmploymentsContext(ctx, store.EmploymentFilter{PersonID: person.ID})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	job := jobs[0]
	_, err = f.Store.UpdateEmploymentContext(ctx, job.ID, job.Revision, store.EmploymentInput{
		PersonID: person.ID, OrganizationID: job.OrganizationID, Title: new("Owner edit"),
		Source: job.Source, SourceRef: job.SourceRef, IsCurrent: &job.IsCurrent,
	})
	require.NoError(t, err)
	firstCities := cities()
	require.Len(t, firstCities, 1)
	require.Equal(t, new("Test City"), firstCities[0].Value.Text)
	takeBack := fmt.Sprintf("%s/research/attempts/%d/take-back", path, attempt.ID)
	assert.Equal(t, 404, post(path+"/research/attempts/999999/take-back").Code)
	rr := post(takeBack)
	require.Equal(t, 200, rr.Code, rr.Body.String())
	assert.JSONEq(t, fmt.Sprintf(`{"attempt_id":%d,"removed":["Location"],"kept":["Role"]}`, attempt.ID), rr.Body.String())
	assert.JSONEq(t, rr.Body.String(), post(takeBack).Body.String())
	assert.Empty(t, cities())
	jobs, err = f.Store.ListEmploymentsContext(ctx, store.EmploymentFilter{PersonID: person.ID})
	require.NoError(t, err)
	require.Len(t, jobs, 1)
	assert.Equal(t, new("Owner edit"), jobs[0].Title)
	page = lookup("same")
	require.Len(t, page.Attempts, 2)
	assert.NotNil(t, page.Attempts[1].Attempt.TakenBackAt)
	assert.Equal(t, "suppressed", page.Attempts[0].Attempt.State)
	assert.Equal(t, new("owner_rejected"), page.Attempts[0].Attempt.FailureClass)
	assert.Empty(t, cities())
	page = lookup("different")
	assert.Equal(t, "succeeded", page.Attempts[0].Attempt.State)
	values := cities()
	require.Len(t, values, 1)
	assert.Equal(t, new("Other City"), values[0].Value.Text)
}
