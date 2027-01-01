package directory_test

import (
	"context"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPulseActivityTimezone(t *testing.T) {
	st := testutil.NewTestStore(t)
	id := storetest.NewPerson(t, st)
	_, err := st.AddPersonDateContext(t.Context(), id, store.PersonDateInput{
		DateKind: store.PersonDateCustom, Label: new("First meeting"), Date: storetest.PartialDate(2010, 11, 4),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	// São Paulo skipped midnight on November 4. At 23:00 there, UTC is already November 5.
	cfg := &config.Config{HomeDir: t.TempDir()}
	cfg.Activity.Timezone = "America/Sao_Paulo"
	srv := api.NewServerWithOptions(api.ServerOptions{
		Config: cfg, Store: st, Logger: slog.New(slog.DiscardHandler),
		Clock: func() time.Time { return time.Date(2018, 11, 5, 1, 0, 0, 0, time.UTC) },
	})
	// Cleanup runs after the test context is canceled.
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse", nil, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var got directory.PulseResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
	assert.Equal(t, "2018-11-04", got.Today)
	assert.Equal(t, cfg.Activity.Timezone, got.Timezone)
	assert.Equal(t, []store.UpcomingPersonDate{{
		PersonID: id, DisplayName: new("Alice Example"), DateKind: store.PersonDateCustom, Label: new("First meeting"), On: got.Today, Years: new(8),
	}}, got.Dates)
}
