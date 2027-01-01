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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/scheduler"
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
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		assert.Equal(t, msgvaultUserAgent(), r.UserAgent())
		assert.Equal(t, street, r.URL.Query().Get("q"))
		_, _ = io.WriteString(w, `[{"lat":"38.1","lon":"-9.2"}]`)
	}))
	defer fake.Close()
	for i, base := range []string{fake.URL, fake.URL + "/other"} {
		cfg := &config.Config{Map: config.MapConfig{GeocoderURL: base, GeocoderConsent: true}}
		sched := scheduler.New(nil)
		require.NoError(t, registerMapGeocodeJob(sched, st, cfg.Map))
		sched.Start()
		t.Cleanup(func() { <-sched.Stop().Done() })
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
		require.NoError(t, sched.TriggerJob("map-geocode"))
		check("geocoder")
		require.NoError(t, sched.TriggerJob("map-geocode"))
		assert.EqualValues(t, i+1, calls.Load())
	}
}
