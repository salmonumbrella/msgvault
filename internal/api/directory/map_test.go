package directory_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/doordash-oss/oapi-codegen-dd/v3/pkg/runtime"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
	"go.kenn.io/msgvault/pkg/client"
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
	assert.Equal(t, "outline", result.Basemap)
	for _, path := range []string{"basemap.pmtiles", "fonts/Example/0-255.pbf", "sprites/light.png"} {
		response := organizationRequest(t, srv, http.MethodGet, "/api/v1/map/"+path, nil, "")
		assert.Equal(t, http.StatusNotFound, response.Code, path)
		assertDirectoryPeopleError(t, response, "map_file_not_found")
	}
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

func TestMapBasemap(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, data := range map[string]string{
		"basemap.pmtiles":                   "0123456789",
		"fonts/Noto Sans Regular/0-255.pbf": "glyphs",
		"sprites/v4/dark@2x.png":            "icons",
		"sprites/v4/day.png":                "day",
		"fonts/Noto Sans Regular/all.pbf":   "all",
		"0-255.pbf":                         "root",
	} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(data), 0o600))
	}
	cfg := &config.Config{Map: config.MapConfig{BasemapDir: dir}}
	srv := api.NewServer(cfg, testutil.NewTestStore(t), nil, slog.New(slog.DiscardHandler))
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })

	const base = "/api/v1/map/"
	server := httptest.NewServer(srv.Router())
	t.Cleanup(server.Close)
	c, err := client.New(server.URL)
	require.NoError(t, err)
	partial, err := c.GetMapBasemapWithResponse(t.Context(), func(_ context.Context, req *http.Request) error {
		req.Header.Set("Range", "bytes=2-4")
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, partial)
	require.Equal(t, http.StatusPartialContent, partial.StatusCode)
	assert.Equal(t, "bytes 2-4/10", partial.HTTPResponse.Header.Get("Content-Range"))
	assert.Equal(t, "private, no-cache", partial.HTTPResponse.Header.Get("Cache-Control"))
	assert.Equal(t, "234", string(partial.Body))

	for path, want := range map[string]string{
		"fonts/Noto%20Sans%20Regular/0-255.pbf": "glyphs",
		"sprites/dark@2x.png":                   "icons",
	} {
		res := organizationRequest(t, srv, http.MethodGet, base+path, nil, "")
		require.Equal(t, http.StatusOK, res.Code, path)
		assert.Equal(t, "application/octet-stream", res.Header().Get("Content-Type"))
		assert.Equal(t, "nosniff", res.Header().Get("X-Content-Type-Options"))
		assert.Equal(t, want, res.Body.String())
	}
	for _, path := range []string{"fonts/%2E%2E/0-255.pbf", "sprites/day.png", "fonts/Noto%20Sans%20Regular/all.pbf"} {
		res := organizationRequest(t, srv, http.MethodGet, base+path, nil, "")
		assert.Equal(t, http.StatusNotFound, res.Code, path)
	}

	invalid, err := c.GetMapBasemapWithResponse(t.Context(), func(_ context.Context, req *http.Request) error {
		req.Header.Set("Range", "bytes=10-")
		return nil
	})
	var apiErr *runtime.ClientAPIError
	require.ErrorAs(t, err, &apiErr)
	require.Equal(t, http.StatusRequestedRangeNotSatisfiable, apiErr.StatusCode())
	require.NotNil(t, invalid)
	require.NotNil(t, invalid.Text416)
	assert.Equal(t, string(invalid.Body), string(*invalid.Text416))
	assert.Contains(t, invalid.HTTPResponse.Header.Get("Content-Type"), "text/plain")

	reported := func() string {
		t.Helper()
		res := organizationRequest(t, srv, http.MethodGet, base+"people", nil, "")
		require.Equal(t, http.StatusOK, res.Code)
		var result directory.MapPeopleResponse
		require.NoError(t, json.Unmarshal(res.Body.Bytes(), &result))
		return result.Basemap
	}
	assert.Equal(t, "local", reported())
	archive := filepath.Join(dir, "basemap.pmtiles")
	require.NoError(t, os.Rename(archive, archive+".away"))
	assert.Equal(t, "missing", reported())
	require.NoError(t, os.Rename(archive+".away", archive))
	assert.Equal(t, "local", reported())
}
