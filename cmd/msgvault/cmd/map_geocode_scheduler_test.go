package cmd

import (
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
	for _, name := range []string{"First Example", "Second Example"} {
		_, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name, Address: street})
		require.NoError(t, err)
	}
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Saved Example"})
	require.NoError(t, err)
	_, err = st.AddPersonAddressContext(ctx, p.ID, store.PersonAddressInput{AddressKind: store.PersonAddressPostal, StreetAddress: new("Saved Street"), GeoURI: new("geo:1,2"), Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	var calls atomic.Int32
	gate := api.NewSerialOperationGate()
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		// A foreground write can proceed before the geocoder replies.
		if _, _, held := gate.Holder(); n == 1 && assert.False(t, held) {
			release, ok := gate.BeginRequestWorkContext(r.Context(), "save person")
			if assert.True(t, ok) {
				_, err := st.CreateStandalonePersonContext(r.Context(), store.PersonCreateInput{Name: "Other Example"})
				release()
				assert.NoError(t, err)
			}
		}
		assert.Equal(t, msgvaultUserAgent(), r.UserAgent())
		assert.Equal(t, street, r.URL.Query().Get("q"))
		_, _ = io.WriteString(w, `[{"lat":"38.1","lon":"-9.2"}]`)
	}))
	t.Cleanup(fake.Close)
	primary, media := daemonjobs.New(nil, slog.Default(), nil, gate, nil)
	media.Start()
	t.Cleanup(func() { <-daemonjobs.Group{primary, media}.Stop().Done() })
	for i, base := range []string{fake.URL, fake.URL + "/other"} {
		cfg := &config.Config{Map: config.MapConfig{GeocoderURL: base, GeocoderConsent: true}}
		require.NoError(t, registerMapGeocodeJob(media, gate, st, cfg.Map))
		srv := api.NewServer(cfg, &storeAPIAdapter{store: st, config: cfg}, nil, slog.Default())
		t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(ctx))) })
		check := func(source string) {
			t.Helper()
			rec := apitest.DoRequest(t, srv.Router(), http.MethodGet, "/api/v1/map/people", nil, nil)
			require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
			var result directory.MapPeopleResponse
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &result))
			require.Len(t, result.People, 3)
			for _, pin := range result.People {
				if pin.ID == p.ID {
					assert.Equal(t, "saved_point", pin.PinSource)
					continue
				}
				assert.Equal(t, source, pin.PinSource)
				if source == "geocoder" {
					assert.InDelta(t, 38.1, pin.Latitude, 1e-8)
					assert.Empty(t, pin.MatchedPlace)
				}
			}
		}
		check("town_center")
		require.NoError(t, media.TriggerJob("map-geocode"))
		check("geocoder")
		require.NoError(t, media.TriggerJob("map-geocode"))
		assert.EqualValues(t, i+1, calls.Load())
	}
	rows, err := st.MapPeopleContext(ctx)
	require.NoError(t, err)
	for _, row := range rows {
		if row.Address.PersonID != p.ID {
			require.NoError(t, st.SupersedePersonAddressContext(ctx, row.Address.PersonID, row.Address.Envelope.ID, nil))
		}
	}
	_, err = st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "New Example", Address: "Other Street"})
	require.NoError(t, err)
	synctest.Test(t, func(t *testing.T) {
		gate := api.NewSerialOperationGate()
		primary, media := daemonjobs.New(nil, slog.Default(), nil, gate, nil)
		require.NoError(t, registerMapGeocodeJob(media, gate, st, config.MapConfig{}))
		media.Start()
		time.Sleep(10 * time.Minute)
		synctest.Wait()
		assert.Empty(t, media.JobStatus()[0].LastError)
		require.NoError(t, daemonjobs.Shutdown(t.Context(), io.Discard, nil, daemonjobs.Group{primary, media}, gate, false))
	})
	answers, err := st.GeocodeAnswersContext(ctx)
	require.NoError(t, err)
	assert.Empty(t, answers)
	assert.EqualValues(t, 2, calls.Load())
}
