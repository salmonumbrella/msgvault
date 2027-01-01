package directory_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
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
	town := create("Town Example", "", &store.PersonAddressInput{Locality: new("Lisbon"), CountryCode: new("PT"), GeoURI: new("geo:91,0")})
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
	}, result.People)
	assert.ElementsMatch(t, []directory.UnplacedPerson{
		{ID: missing, DisplayName: "Missing Example", Address: "Ontario", Reason: "no_town"},
		{ID: unknown, DisplayName: "Unknown Example", Address: "Remote", Reason: "town_not_found"},
	}, result.Unplaced)
	var places directory.MapPlacesResponse
	get("places?q=lisb", &places)
	require.NotEmpty(t, places.Places)
	assert.Equal(t, geocode.Place{Label: "Lisbon, Lisbon, Portugal", Latitude: 38.72509, Longitude: -9.1498}, places.Places[0])
	response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/places?q=%20", nil, "")
	assert.Equal(t, http.StatusBadRequest, response.Code)
}
