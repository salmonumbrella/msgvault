package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	for _, days := range []string{"", "0", "367", "text", "7&days=367", "%ZZ"} {
		rec := get("?days=" + days)
		assert.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Contains(t, rec.Body.String(), "invalid_days")
	}
	assert.Equal(t, http.StatusOK, get("?days=366").Code)
	for query, since := range map[string]string{"": "2026-08-01", "?days=1": "2026-08-30"} {
		rec := get(query)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		var report sweep.ModelUsageReport
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &report))
		assert.Equal(t, since, report.Since)
	}
}
