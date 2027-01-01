package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/scheduler/daemonjobs"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestMapGeocodeJob(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	const street = "14 Example Row, Lisbon, Portugal"
	_, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "First Example", Address: street})
	require.NoError(t, err)
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Saved Example"})
	require.NoError(t, err)
	_, err = st.AddPersonAddressContext(ctx, p.ID, store.PersonAddressInput{AddressKind: store.PersonAddressPostal, StreetAddress: new("Saved Street"), GeoURI: new("geo:1,2"), Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	gate := api.NewSerialOperationGate()
	var requests atomic.Int32
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _, held := gate.Holder()
		assert.False(t, held)
		assert.Equal(t, msgvaultUserAgent(), r.UserAgent())
		assert.Equal(t, street, r.URL.Query().Get("q"))
		if requests.Add(1) == 1 {
			http.Error(w, street, http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `[{"lat":"38.1","lon":"-9.2"}]`)
	}))
	t.Cleanup(fake.Close)
	primary, media := daemonjobs.New(nil, slog.Default(), nil, gate, nil)
	media.Start()
	t.Cleanup(func() { <-daemonjobs.Group{primary, media}.Stop().Done() })
	cfg := &config.Config{Map: config.MapConfig{GeocoderURL: fake.URL, GeocoderConsent: true}}
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	require.NoError(t, registerMapGeocodeJob(media, gate, st, cfg.Map, logger))
	require.ErrorContains(t, media.TriggerJob("map-geocode"), "HTTP 503")
	assert.Contains(t, logs.String(), `level=WARN msg="Map address lookup failed" error="geocoder returned HTTP 503"`)
	assert.NotContains(t, logs.String(), "Lisbon")

	require.NoError(t, media.TriggerJob("map-geocode"))

	srv := api.NewServer(cfg, &storeAPIAdapter{store: st, config: cfg}, nil, slog.Default())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(ctx))) })
	rec := apitest.DoRequest(t, srv.Router(), http.MethodGet, "/api/v1/map/people", nil, nil)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var result directory.MapPeopleResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
	require.Len(t, result.People, 2)
	for _, pin := range result.People {
		if pin.ID == p.ID {
			assert.Equal(t, "saved_point", pin.PinSource)
			continue
		}
		assert.Equal(t, "geocoder", pin.PinSource)
		assert.InDelta(t, 38.1, pin.Latitude, 1e-8)
		assert.Empty(t, pin.MatchedPlace)
	}

	_, err = st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "New Example", Address: "Other Street"})
	require.NoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		gate := api.NewSerialOperationGate()
		primary, media := daemonjobs.New(nil, slog.Default(), nil, gate, nil)
		require.NoError(t, registerMapGeocodeJob(media, gate, st, config.MapConfig{}, logger))
		media.Start()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		assert.Empty(t, media.JobStatus()[0].LastError)
		require.NoError(t, daemonjobs.Shutdown(t.Context(), io.Discard, nil, daemonjobs.Group{primary, media}, gate, false))
	})
}
