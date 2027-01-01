package directory_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"log/slog"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/enrichment"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestGetPersonResearch(t *testing.T) {
	t.Parallel()
	st := testutil.NewTestStore(t)
	cfg := &config.Config{Server: config.ServerConfig{APIPort: 8080, APIKey: "research-test-key"}}
	cfg.People.Enrichment.Enabled = true
	srv := api.NewServer(cfg, researchStore{st}, nil, slog.Default())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	router := srv.Router()
	id := seedAPIPerson(t, st)
	path := fmt.Sprintf("/api/v1/people/%d/research", id)
	owner := map[string]string{"X-Api-Key": cfg.Server.APIKey}
	response := apitest.DoRequest(t, router, http.MethodGet, path, nil, owner)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var body struct {
		Attempts []enrichment.PersonResearchAttempt `json:"attempts"`
	}
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body))
	require.Len(t, body.Attempts, 1)
	assert.Equal(t, id, body.Attempts[0].Attempt.PersonID)
	assert.Equal(t, http.StatusUnauthorized, apitest.DoRequest(t, router, http.MethodGet, path, nil, nil).Code)
	assert.Equal(t, http.StatusBadRequest, apitest.DoRequest(t, router, http.MethodGet, path+"?limit=201", nil, owner).Code)
}

type researchStore struct{ *store.Store }

func (researchStore) ListPersonResearchContext(_ context.Context, id, _ int64, _ int) ([]enrichment.PersonResearchAttempt, error) {
	return []enrichment.PersonResearchAttempt{{Attempt: enrichment.PersonEnrichmentAttempt{PersonID: id}}}, nil
}
