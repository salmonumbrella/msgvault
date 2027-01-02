package directory_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/store"
)

func TestMapRoutes(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	create := func(name, text string, address *store.PersonAddressInput) int64 {
		t.Helper()
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name, Address: text})
		require.NoError(t, err)
		if address != nil {
			address.AddressKind = store.PersonAddressPostal
			address.Envelope.Source = store.ProvenanceUser
			_, err = st.AddPersonAddressContext(ctx, p.ID, *address)
			require.NoError(t, err)
		}
		return p.ID
	}
	saved := create("Saved Example", "", &store.PersonAddressInput{Locality: new("Paris"), GeoURI: new("geo:1,2;u=5")})
	typed := create("Typed Example", "King City, ON", nil)
	town := create("Town Example", "", &store.PersonAddressInput{Locality: new("Lisbon"), FreeText: new("Paris"), CountryCode: new("PT"), GeoURI: new("geo:1,2,garbage")})
	freeText := create("Free Text Example", "", &store.PersonAddressInput{FreeText: new("12 Example Road, Lisbon"), CountryCode: new("PT")})
	label := create("Label Example", "", &store.PersonAddressInput{Label: new("Home"), CountryName: new("United States")})
	copied := create("Copied Example", "", &store.PersonAddressInput{Label: new("Home")})
	edited := create("Edited Example", "", &store.PersonAddressInput{OriginalValue: "Lisbon, Portugal", CountryCode: new("PT")})
	missing := create("Missing Example", "", &store.PersonAddressInput{Region: new("Ontario")})
	unknown := create("Unknown Example", "Remote", nil)
	get := func(path string, body any) {
		t.Helper()
		response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/"+path, nil, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), body))
	}
	var result directory.MapPeopleResponse
	get("people", &result)
	assert.ElementsMatch(t, []directory.PlacedPerson{
		{ID: saved, DisplayName: "Saved Example", Address: "Paris", Latitude: 1, Longitude: 2, PinSource: "saved_point"},
		{ID: typed, DisplayName: "Typed Example", Address: "King City, ON", Latitude: 43.92856, Longitude: -79.52694, PinSource: "town_center", MatchedPlace: "King City, Ontario, Canada"},
		{ID: town, DisplayName: "Town Example", Address: "Lisbon, PT", Latitude: 38.72509, Longitude: -9.1498, PinSource: "town_center", MatchedPlace: "Lisbon, Lisbon, Portugal"},
		{ID: freeText, DisplayName: "Free Text Example", Address: "12 Example Road, Lisbon, PT", Latitude: 38.72509, Longitude: -9.1498, PinSource: "town_center", MatchedPlace: "Lisbon, Lisbon, Portugal"},
	}, result.People)
	assert.ElementsMatch(t, []directory.UnplacedPerson{
		{ID: label, DisplayName: "Label Example", Address: "United States", Reason: "no_town"},
		{ID: copied, DisplayName: "Copied Example", Address: "Home", Reason: "no_town"},
		{ID: edited, DisplayName: "Edited Example", Address: "PT", Reason: "no_town"},
		{ID: missing, DisplayName: "Missing Example", Address: "Ontario", Reason: "no_town"},
		{ID: unknown, DisplayName: "Unknown Example", Address: "Remote", Reason: "town_not_found"},
	}, result.Unplaced)
	const server = "https://geo.example/base"
	require.NoError(t, st.SaveGeocodeAnswerContext(ctx, "Lisbon, PT", store.GeocodeAnswer{Server: server, Latitude: new(1.0), Longitude: new(2.0), LookedUpAt: time.Now()}))
	require.NoError(t, st.SaveGeocodeAnswerContext(ctx, "Remote", store.GeocodeAnswer{Server: server, LookedUpAt: time.Now()}))
	withGeocoder := func(endpoint string) directory.MapPeopleResponse {
		t.Helper()
		enabled := api.NewServer(&config.Config{Map: config.MapConfig{GeocoderURL: endpoint, GeocoderConsent: true}}, st, nil, slog.Default())
		t.Cleanup(func() { require.NoError(t, enabled.Shutdown(context.WithoutCancel(ctx))) })
		response := organizationRequest(t, enabled, http.MethodGet, "/api/v1/map/people", nil, "")
		require.Equal(t, http.StatusOK, response.Code)
		var on directory.MapPeopleResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &on))
		return on
	}
	pending := withGeocoder(server + "/other")
	assert.Contains(t, pending.Unplaced, directory.UnplacedPerson{ID: unknown, DisplayName: "Unknown Example", Address: "Remote", Reason: "lookup_pending"})
	assert.Equal(t, result.People, pending.People)
	on := withGeocoder(server)
	assert.Equal(t, "geo.example", on.GeocoderHost)
	assert.Contains(t, on.People, directory.PlacedPerson{ID: town, DisplayName: "Town Example", Address: "Lisbon, PT", Latitude: 1, Longitude: 2, PinSource: "geocoder"})
	assert.Contains(t, on.Unplaced, directory.UnplacedPerson{ID: unknown, DisplayName: "Unknown Example", Address: "Remote", Reason: "lookup_not_found"})
	response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/people", nil, "")
	assert.NotContains(t, response.Body.String(), "geocoder_host")
	var off directory.MapPeopleResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &off))
	assert.Equal(t, result, off)
	var places directory.MapPlacesResponse
	get("places?q=lisb", &places)
	require.NotEmpty(t, places.Places)
	assert.Equal(t, geocode.Place{Label: "Lisbon, Lisbon, Portugal", Latitude: 38.72509, Longitude: -9.1498}, places.Places[0])
	get("places?q=l", &places)
	get("places?q="+strings.Repeat("é", 120), &places)
	for _, q := range []string{"%20", strings.Repeat("é", 121)} {
		response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/places?q="+q, nil, "")
		assert.Equal(t, http.StatusBadRequest, response.Code)
		assert.Contains(t, response.Body.String(), "invalid_q")
	}
}
