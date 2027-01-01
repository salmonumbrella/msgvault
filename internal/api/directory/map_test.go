package directory_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
)

func TestMapRoutes(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	create := func(name, text string, address *store.PersonAddressInput) int64 {
		t.Helper()
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name, Address: text, Org: "Example Co"})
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
	now := time.Now().UTC().Truncate(time.Second)
	last := now.Add(-24*time.Hour - 12*time.Hour)
	activityfixture.CleanContactStates(t, st, saved)
	_, err := st.DB().ExecContext(ctx, st.Rebind(`UPDATE person_contact_state SET last_contact_at = ?, interaction_count = 1 WHERE person_id = ?`), last, saved)
	require.NoError(t, err)
	_, err = st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
		PersonID: saved, DefinitionSlug: store.AttributeSlugContactFrequency,
		Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(1))}, Source: store.ProvenanceUser,
	})
	require.NoError(t, err)
	get := func(path string, body any) {
		t.Helper()
		response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/"+path, nil, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), body))
	}
	var result directory.MapPeopleResponse
	get("people", &result)
	assert.ElementsMatch(t, []directory.PlacedPerson{
		{ID: saved, Organizations: []string{"Example Co"}, LastContactAt: &last, DaysOverdue: new(0), DisplayName: "Saved Example", Address: "Paris", Latitude: 1, Longitude: 2, PinSource: "saved_point"},
		{ID: typed, Organizations: []string{"Example Co"}, DisplayName: "Typed Example", Address: "King City, ON", Latitude: 43.92856, Longitude: -79.52694, PinSource: "town_center", MatchedPlace: "King City, Ontario, Canada"},
		{ID: town, Organizations: []string{"Example Co"}, DisplayName: "Town Example", Address: "Lisbon, PT", Latitude: 38.72509, Longitude: -9.1498, PinSource: "town_center", MatchedPlace: "Lisbon, Lisbon, Portugal"},
		{ID: freeText, Organizations: []string{"Example Co"}, DisplayName: "Free Text Example", Address: "12 Example Road, Lisbon, PT", Latitude: 38.72509, Longitude: -9.1498, PinSource: "town_center", MatchedPlace: "Lisbon, Lisbon, Portugal"},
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

func TestMapAdjustPin(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	id := seedAPIPerson(t, st)
	path := personProfilePath(id)
	for i, town := range []string{"Paris", "Lisbon"} {
		_, err := st.AddPersonAddressContext(t.Context(), id, store.PersonAddressInput{
			AddressKind: store.PersonAddressPostal, Locality: &town,
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser, Pref: new(2 - i), Ordinal: new(i)},
		})
		require.NoError(t, err)
	}

	var second store.PersonAddress
	for _, geo := range []*string{new("geo:1.250000,-2.500000"), nil} {
		read := organizationRequest(t, srv, http.MethodGet, path, nil, "")
		require.Equal(t, http.StatusOK, read.Code, read.Body.String())
		var profile store.PersonProfile
		require.NoError(t, json.Unmarshal(read.Body.Bytes(), &profile))
		require.Len(t, profile.Addresses, 2)
		if geo != nil {
			second = profile.Addresses[1]
		}

		// Decode the same response into the writable fields for the replacement.
		var inputs struct {
			Addresses []store.PersonAddressInput `json:"addresses"`
		}
		require.NoError(t, json.Unmarshal(read.Body.Bytes(), &inputs))
		first := inputs.Addresses[0]
		first.GeoURI = geo
		body, err := json.Marshal(store.PersonProfilePatch{Addresses: &store.PersonAddressPatch{
			Supersede: []int64{profile.Addresses[0].Envelope.ID},
			Add:       []store.PersonAddressInput{first},
		}})
		require.NoError(t, err)
		write := organizationRequest(t, srv, http.MethodPatch, path, body, read.Header().Get("ETag"))
		require.Equal(t, http.StatusOK, write.Code, write.Body.String())
		var updated store.PersonProfile
		require.NoError(t, json.Unmarshal(write.Body.Bytes(), &updated))
		require.Len(t, updated.Addresses, 2)
		assert.Equal(t, second, updated.Addresses[1])
		assert.Equal(t, geo, updated.Addresses[0].GeoURI)

		response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/people", nil, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var result directory.MapPeopleResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &result))
		require.Len(t, result.People, 1)
		pin := result.People[0]
		assert.Equal(t, id, pin.ID)
		assert.Equal(t, "Lisbon", pin.Address)
		if geo != nil {
			assert.Equal(t, "saved_point", pin.PinSource)
			assert.InDelta(t, 1.25, pin.Latitude, 1e-7)
			assert.InDelta(t, -2.5, pin.Longitude, 1e-7)
		} else {
			assert.Equal(t, "town_center", pin.PinSource)
			assert.Equal(t, "Lisbon, Lisbon, Portugal", pin.MatchedPlace)
		}
	}
}
