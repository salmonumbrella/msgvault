package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query/querytest"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/sweep"
	"go.kenn.io/msgvault/internal/testutil"
)

type usageTestStore struct{ *store.Store }

func (st usageTestStore) ModelUsage(ctx context.Context, since time.Time) (sweep.ModelUsageReport, error) {
	return sweep.New(st.Store).ModelUsage(ctx, since)
}

func TestSettingsModelUsage(t *testing.T) {
	st := testutil.NewTestStore(t)
	srv := NewServerWithOptions(ServerOptions{
		Config: &config.Config{Server: config.ServerConfig{APIPort: 8080, APIKey: "owner-secret"}},
		Store:  usageTestStore{st}, Engine: &querytest.MockEngine{}, Logger: testLogger(),
	})
	srv.clock = func() time.Time { return time.Date(2026, 8, 30, 0, 0, 0, 0, time.UTC) }
	const path = "/api/v1/settings/model-usage"
	get := func(query string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path+query, nil)
		req.Header.Set("X-Api-Key", "owner-secret")
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		return rec
	}
	for _, days := range []string{"", "0", "367", "text"} {
		rec := get("?days=" + days)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "invalid_days")
	}
	assert.Equal(t, http.StatusOK, get("?days=366").Code)
	_, err := st.DB().ExecContext(t.Context(), st.Rebind(`INSERT INTO person_sweep_commitment_calls
		(run_id, provider_fingerprint, utc_day, input_tokens, output_tokens, cost_micro_usd, latency_milliseconds, failure_class, created_at)
		VALUES ('private-run', 'private-profile', '2026-08-01',10,2,0,15, 'timeout', ?)`), st.TimestampParam(srv.clock().AddDate(0, 0, -29)))
	require.NoError(t, err)
	rec := get("")
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"since":"2026-08-01","rows":[{"day":"2026-08-01","feature":"promises","provider":"Unknown provider","model":null,"calls":1,"input_tokens":10,"output_tokens":2,"cost_micro_usd":null,"failures":1}],
 "recent":[{"time":"2026-08-01T00:00:00Z","feature":"promises","provider":"Unknown provider","model":null,"status":"failed","input_tokens":10,"output_tokens":2,"cost_micro_usd":null,"latency_milliseconds":15,"failure_class":"timeout"}]}`, rec.Body.String())
	assert.JSONEq(t, `{"since":"2026-08-30","rows":[],"recent":[]}`, get("?days=1").Body.String())

	srv.agentGrants = agentgrant.NewRegistry()
	_, token, _, err := srv.agentGrants.Issue("agent", []agentgrant.Permission{agentgrant.PermissionSearchRead}, []agentgrant.SourceRef{{ID: 1, Type: "gmail", Identifier: "owner@example.test"}}, time.Time{})
	require.NoError(t, err)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
	req.Header.Set(apiprotocol.AgentTokenHeader, token)
	denied := httptest.NewRecorder()
	srv.Router().ServeHTTP(denied, req)
	assert.Equal(t, http.StatusUnauthorized, denied.Code)
}
