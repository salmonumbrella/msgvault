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
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/personenrichment"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/enrichmenttest"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestGetPersonResearch(t *testing.T) {
	t.Parallel()
	st := testutil.NewTestStore(t)
	cfg := &config.Config{Server: config.ServerConfig{APIPort: 8080, APIKey: "research-test-key"}}
	cfg.People.Enrichment.Enabled = true
	srv := api.NewServer(cfg, &storeAPIAdapter{store: st, config: cfg}, nil, slog.Default())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	router := srv.Router()
	ctx := t.Context()
	person := storetest.MustPromotedPerson(ctx, t, st, "alex@example.com", "Alex Example")
	repo := enrichment.New(st)
	profile := enrichmenttest.Profile(t)
	_, err := repo.EnsurePersonEnrichmentProfile(ctx, profile)
	require.NoError(t, err)
	_, _, err = repo.GrantPersonEnrichmentConsent(ctx, profile.Fingerprint, "test")
	require.NoError(t, err)
	_, err = st.SetPersonTrackingContext(ctx, person.ID, true)
	require.NoError(t, err)
	now := time.Now().UTC()
	run, _, err := repo.StartRun(ctx, personenrichment.RunStart{
		Kind: "scheduled", RequestedBy: "research-test", RequestedAt: now,
	})
	require.NoError(t, err)
	attempt := enrichmenttest.Attempt(t, st, profile, run.ID, person, now, "research-worker", "a")
	path := fmt.Sprintf("/api/v1/people/%d/research", person.ID)
	owner := map[string]string{"X-Api-Key": cfg.Server.APIKey}
	response := apitest.DoRequest(t, router, http.MethodGet, path+"?before_id=&limit=20", nil, owner)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body struct {
		Attempts []enrichment.PersonResearchAttempt `json:"attempts"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Len(t, body.Attempts, 1)
	assert.Equal(t, attempt.ID, body.Attempts[0].Attempt.ID)
	assert.Equal(t, person.ID, body.Attempts[0].Attempt.PersonID)
	assert.Equal(t, http.StatusUnauthorized, apitest.DoRequest(t, router, http.MethodGet, path, nil, nil).Code)
	for _, query := range []string{"?limit=201", "?before_id=-1", "?before_id=&before_id=2"} {
		assert.Equal(t, http.StatusBadRequest, apitest.DoRequest(t, router, http.MethodGet, path+query, nil, owner).Code)
	}
}
