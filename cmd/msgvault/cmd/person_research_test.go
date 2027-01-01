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
