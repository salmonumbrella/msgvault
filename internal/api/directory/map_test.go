package directory_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/store"
)

func createAddressPerson(t *testing.T, st *store.Store, name, text string, address *store.PersonAddressInput) int64 {
	t.Helper()
	ctx := t.Context()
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

func TestMapRoutes(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	saved := createAddressPerson(t, st, "Saved Example", "", &store.PersonAddressInput{Locality: new("Paris"), GeoURI: new("geo:1,2;u=5")})
	typed := createAddressPerson(t, st, "Typed Example", "King City, ON", nil)
	town := createAddressPerson(t, st, "Town Example", "", &store.PersonAddressInput{Locality: new("Lisbon"), FreeText: new("Paris"), CountryCode: new("PT"), GeoURI: new("geo:1,2,garbage")})
	freeText := createAddressPerson(t, st, "Free Text Example", "", &store.PersonAddressInput{FreeText: new("12 Example Road, Lisbon"), CountryCode: new("PT")})
	label := createAddressPerson(t, st, "Label Example", "", &store.PersonAddressInput{Label: new("Home"), CountryName: new("United States")})
	copied := createAddressPerson(t, st, "Copied Example", "", &store.PersonAddressInput{Label: new("Home")})
	edited := createAddressPerson(t, st, "Edited Example", "", &store.PersonAddressInput{OriginalValue: "Lisbon, Portugal", CountryCode: new("PT")})
	missing := createAddressPerson(t, st, "Missing Example", "", &store.PersonAddressInput{Region: new("Ontario")})
	unknown := createAddressPerson(t, st, "Unknown Example", "Remote", nil)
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
