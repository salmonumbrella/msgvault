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
	"go.kenn.io/msgvault/internal/jobctx"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/scheduler"
	"go.kenn.io/msgvault/internal/scheduler/daemonjobs"
	"go.kenn.io/msgvault/internal/scheduler/enrichmentjob"
	"go.kenn.io/msgvault/internal/store"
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

func TestStartPersonResearch(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	person := enrichmenttest.Person(t, f, "alex@example.com")
	provider, _, _ := enrichmenttest.WorkerProfile(t, f, "local", "TEST_RESEARCH_KEY")
	fixture, err := os.ReadFile("../../../internal/personenrichment/testdata/exa_people_success.json")
	require.NoError(t, err)
	result := strings.NewReplacer("Test User", "Schedule Person", "Example Labs", "Synthetic Schedule Company").Replace(string(fixture))
	entered, release := make(chan struct{}, 1), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	fake := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			w.WriteHeader(http.StatusUnauthorized)
			return
		case 2:
			entered <- struct{}{}
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(result))
	}))
	t.Cleanup(fake.Close)
	original := http.DefaultTransport
	http.DefaultTransport = fake.Client().Transport
	t.Cleanup(func() { http.DefaultTransport = original })
	provider.Endpoint = fake.URL + "/search"
	cfg := enrichmenttest.Config(t)
	cfg.HomeDir = cfg.Data.DataDir
	cfg.Server = config.ServerConfig{APIPort: 8080, APIKey: "research-test-key"}
	cfg.People.Enrichment = personenrichment.Config{Enabled: true, SuppressionKeyEnv: "TEST_RESEARCH_SUPPRESSION", Providers: []personenrichment.ProviderConfig{provider}}
	cfg.People.Enrichment.ApplyDefaults()
	t.Setenv(cfg.People.Enrichment.SuppressionKeyEnv, strings.Repeat("s", 32))
	t.Setenv(provider.APIKeyEnv, "local-test")
	gate := api.NewSerialOperationGate()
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
	adapter := &storeAPIAdapter{store: f.Store, config: cfg}
	srv := api.NewServerWithOptions(api.ServerOptions{Config: cfg, Store: adapter, Logger: slog.Default(), OperationGate: gate})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(ctx))) })
	router := srv.Router()
	owner := map[string]string{"X-Api-Key": cfg.Server.APIKey}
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
	for _, url := range []string{start, path + "/research/citations/1/link"} {
		assert.Equal(t, 401, apitest.DoRequest(t, router, http.MethodPost, url, nil, nil).Code)
	}
	refuse(start, data, 409, "research_disabled")
	adapter.research = runner
	refuse(start, "{", 400, "")
	refuse(start, body(fingerprint, " "), 400, "")
	refuse(start, body("invalid", "lookup"), 422, "invalid_profile")
	refuse(start, body(strings.Repeat("b", 64), "lookup"), 422, "invalid_profile")
	refuse("/api/v1/people/999999/research/runs", data, 404, "")
	refuse(start, data, 409, "research_not_tracked")
	_, err = f.Store.SetPersonTrackingContext(ctx, person.ID, true)
	require.NoError(t, err)
	refuse(start, data, 409, "research_not_consented")
	_, _, err = runner.Store.GrantPersonEnrichmentConsent(ctx, fingerprint, "test")
	require.NoError(t, err)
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
	first := <-replies
	require.Equal(t, 202, first.Code, first.Body.String())
	var run directory.StartPersonResearchResponse
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &run))
	require.Positive(t, run.RunID)
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		history, err := runner.Store.ListPersonResearchContext(ctx, person.ID, 0, 10)
		require.NoError(t, err)
		require.FailNow(t, "provider never called", "%+v", history)
	}
	job := <-started
	repeat := make(chan *httptest.ResponseRecorder, 1)
	go func() { repeat <- post(start, data) }()
	select {
	case <-jobctx.PreemptionSignal(job):
	case <-time.After(5 * time.Second):
		require.FailNow(t, "waiting request did not ask the job to yield")
	}
	require.NoError(t, job.Err())
	unblock()
	replay := <-repeat
	require.Equal(t, 202, replay.Code, replay.Body.String())
	assert.JSONEq(t, first.Body.String(), replay.Body.String())
	other := <-replies
	require.Equal(t, 202, other.Code, other.Body.String())
	assert.JSONEq(t, first.Body.String(), other.Body.String())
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
	refuse(link, "", 409, "contact_point_exists")
	profile := apitest.DoRequest(t, router, http.MethodGet, path+"/profile", nil, owner)
	require.Equal(t, 200, profile.Code)
	var current store.PersonProfile
	require.NoError(t, json.Unmarshal(profile.Body.Bytes(), &current))
	require.Len(t, current.ContactPoints, 1)
	assert.Equal(t, citation.CanonicalURL, current.ContactPoints[0].OriginalValue)
}
