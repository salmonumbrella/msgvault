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
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestMapViewsRoutes(t *testing.T) {
	t.Parallel()
	// A burst above the default, for the many refused saves below.
	srv := api.NewServer(&config.Config{Server: config.ServerConfig{APIPort: 8080, RateLimitBurst: 64}},
		testutil.NewTestStore(t), nil, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	const path = "/api/v1/map/views"
	get := func() string {
		t.Helper()
		response := organizationRequest(t, srv, http.MethodGet, path, nil, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		assert.Equal(t, "no-store", response.Header().Get("Cache-Control"))
		return response.Body.String()
	}
	assert.JSONEq(t, `{"revision":0,"views":[]}`, get())
	for _, tc := range []struct{ body, message string }{
		// Nothing is saved yet, so a revision read as zero would be accepted.
		{`{"views":[]}`, "Send the revision you last read."},
		{`{"revision":null,"views":[]}`, "Send the revision you last read."},
		{`{"revision":0}`, "Include the list of views."},
		{`{"revision":0,"views":null}`, "Include the list of views."},
		{`{"revision":0,"views":[{"id":0,"name":" ","query":"","west":0,"east":1,"south":0,"north":1}]}`, "Give the view a name."},
	} {
		response := organizationRequest(t, srv, http.MethodPut, path, []byte(tc.body), "")
		require.Equal(t, http.StatusBadRequest, response.Code)
		assert.Contains(t, response.Body.String(), "invalid_map_views")
		assert.Contains(t, response.Body.String(), tc.message)
	}
	body := []byte(`{"revision":0,"views":[{"id":0,"name":" Fiji ","query":"","west":170,"east":190,"south":-20,"north":-14}]}`)
	response := organizationRequest(t, srv, http.MethodPut, path, body, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.JSONEq(t, `{"revision":1,"views":[{"id":1,"name":"Fiji","query":"","west":170,"east":190,"south":-20,"north":-14}]}`, response.Body.String())
	assert.JSONEq(t, response.Body.String(), get())
	var wire generated.SaveMapViewsResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &wire))
	require.NoError(t, wire.Validate(), "a saved view may have no filter")
	conflict := organizationRequest(t, srv, http.MethodPut, path, body, "")
	assert.Equal(t, http.StatusConflict, conflict.Code)
	assert.Contains(t, conflict.Body.String(), "map_views_changed")

	// Decoded alone, a field left out would pass as an empty filter, an edge at zero or a new view.
	before := get()
	for _, field := range []string{"id", "name", "query", "west", "south", "east", "north"} {
		for _, null := range []bool{false, true} {
			view := map[string]any{"id": 1, "name": "Fiji", "query": "", "west": -1, "south": -1, "east": 1, "north": 1}
			if null {
				view[field] = nil
			} else {
				delete(view, field)
			}
			body, err := json.Marshal(map[string]any{"revision": 1, "views": []any{view}})
			require.NoError(t, err)
			response := organizationRequest(t, srv, http.MethodPut, path, body, "")
			require.Equal(t, http.StatusBadRequest, response.Code, "%s, null %t: %s", field, null, response.Body.String())
			assert.Contains(t, response.Body.String(), "invalid_map_views")
			assert.Contains(t, response.Body.String(), "Every view needs a value for "+field+".")
			assert.JSONEq(t, before, get())
		}
	}
}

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
