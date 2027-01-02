package directory

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

type MapStore interface {
	MapPeopleContext(ctx context.Context) ([]store.MapPersonRow, error)
	MapViewsContext(ctx context.Context) (store.MapViews, error)
	SaveMapViewsContext(ctx context.Context, views store.MapViews) (store.MapViews, error)
}

type MapPerson struct {
	ID          int64  `json:"id"`
	DisplayName string `json:"display_name"`
	Address     string `json:"address"`
}

type PlacedPerson struct {
	MapPerson

	Organizations []string   `json:"organizations" nullable:"false"`
	LastContactAt *time.Time `json:"last_contact_at,omitzero" nullable:"false"`
	DaysOverdue   *int       `json:"days_overdue,omitzero" nullable:"false" doc:"Whole days overdue, including zero for less than a day. Only present when overdue."`
	Latitude      float64    `json:"latitude"`
	Longitude     float64    `json:"longitude"`
	PinSource     string     `json:"pin_source" enum:"saved_point,town_center" doc:"saved_point uses coordinates saved with the address; town_center uses the center of the matched town"`
	MatchedPlace  string     `json:"matched_place,omitzero" doc:"Matched town, region, and country; present only when pin_source is town_center"`
}

type UnplacedPerson struct {
	MapPerson

	Reason string `json:"reason" enum:"no_town,town_not_found" doc:"no_town means the address has no town or address text to read; town_not_found means no single town could be matched. A one-line address needs its region or country at the end or in its own field"`
}

type MapPeopleResponse struct {
	People   []PlacedPerson   `json:"people"`
	Unplaced []UnplacedPerson `json:"unplaced"`
}

type MapPlacesResponse struct {
	Places []geocode.Place `json:"places"`
}

func (resolve Routes) RegisterMapRoutes(api huma.API) {
	people := apiwire.NewOperation("listMapPeople", http.MethodGet, "/map/people", "List map locations for saved people from their postal addresses")
	people.Responses = apiwire.JSONResponsesFor[MapPeopleResponse](api)
	apiwire.AddErrorResponses(api, people.Responses, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, people, resolve.bind((*Handler).handleMapPeople))

	places := apiwire.NewOperation("searchMapPlaces", http.MethodGet, "/map/places", "Find up to five towns by name using built-in data")
	places.Parameters = []*huma.Param{apiwire.QueryStringParam("q", "Town name or the start of one. Add a region, a country, or both after commas to narrow the search, as in King City, Ontario, Canada.", true)}
	places.Responses = apiwire.JSONResponsesFor[MapPlacesResponse](api)
	apiwire.AddErrorResponses(api, places.Responses, http.StatusBadRequest, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, places, resolve.bind((*Handler).handleMapPlaces))

	list := apiwire.NewOperation("listMapViews", http.MethodGet, "/map/views", "List saved map views in display order")
	list.Responses = apiwire.JSONResponsesFor[store.MapViews](api)
	apiwire.AddErrorResponses(api, list.Responses, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, list, resolve.bind((*Handler).handleMapViews))

	save := apiwire.NewOperation("saveMapViews", http.MethodPut, "/map/views", "Replace the whole list of saved map views")
	save.RequestBody = apiwire.JSONRequestBodyFor[store.MapViews](api)
	save.Responses = apiwire.JSONResponsesFor[store.MapViews](api)
	apiwire.AddErrorResponses(api, save.Responses, http.StatusBadRequest, http.StatusConflict, http.StatusServiceUnavailable)
	apiwire.RegisterRawRoute(api, save, resolve.bind((*Handler).handleMapViews))
}

func (s *Handler) handleMapViews(w http.ResponseWriter, r *http.Request) {
	st, ok := s.Store.(MapStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "map_unavailable", "The people map is unavailable")
		return
	}
	var views store.MapViews
	var err error
	if r.Method == http.MethodPut {
		fields, ok := apiwire.DecodeEntityRequestFields(w, r, &views, "map views")
		if !ok {
			return
		}
		// Decoded alone, no revision would read as that of an archive with nothing saved.
		if value, ok := fields["revision"]; !ok || apiwire.IsJSONNull(value) {
			apiwire.WriteError(w, http.StatusBadRequest, "invalid_map_views", "Send the revision you last read.")
			return
		}
		if field := missingMapViewField(fields["views"]); field != "" {
			apiwire.WriteError(w, http.StatusBadRequest, "invalid_map_views", "Every view needs a value for "+field+".")
			return
		}
		views, err = st.SaveMapViewsContext(r.Context(), views)
	} else {
		views, err = st.MapViewsContext(r.Context())
	}
	invalid, badInput := errors.AsType[store.InvalidMapViewsError](err)
	switch {
	case badInput:
		apiwire.WriteError(w, http.StatusBadRequest, "invalid_map_views", invalid.Error())
	case errors.Is(err, store.ErrMapViewsChanged):
		apiwire.WriteError(w, http.StatusConflict, "map_views_changed", "The saved map views have changed since you read them. Read them again, then retry.")
	case err != nil:
		s.writePersonError(w, err)
	default:
		w.Header().Set("Cache-Control", "no-store")
		apiwire.WriteJSON(w, http.StatusOK, views)
	}
}

// missingMapViewField names a field that a view leaves out or sends as null. Decoding
// alone would read it as an empty filter, a map edge at zero or a new view.
func missingMapViewField(list jsontext.Value) string {
	var views []map[string]jsontext.Value
	if err := json.Unmarshal(list, &views); err != nil {
		return "" // There is no list, which the store refuses.
	}
	for _, view := range views {
		for _, field := range []string{"id", "name", "query", "west", "south", "east", "north"} {
			if value, ok := view[field]; !ok || apiwire.IsJSONNull(value) {
				return field
			}
		}
	}
	return ""
}

func (s *Handler) handleMapPlaces(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if q == "" || utf8.RuneCountInString(q) > 120 {
		apiwire.RejectBadParam(w, apiwire.NewParamError("q", "q must contain 1 to 120 characters"))
		return
	}
	places, err := geocode.Search(q)
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	apiwire.WriteJSON(w, http.StatusOK, MapPlacesResponse{Places: places})
}

func (s *Handler) handleMapPeople(w http.ResponseWriter, r *http.Request) {
	st, ok := s.Store.(MapStore)
	if !ok {
		apiwire.WriteError(w, http.StatusServiceUnavailable, "map_unavailable", "The people map is unavailable")
		return
	}
	rows, err := st.MapPeopleContext(r.Context())
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	result := MapPeopleResponse{People: []PlacedPerson{}, Unplaced: []UnplacedPerson{}}
	var pending []PlacedPerson
	var addresses []geocode.Address
	for _, row := range rows {
		a, text := mapAddress(row.Address)
		person := PlacedPerson{
			ID:            row.Person.ID,
			Address:       text,
			Organizations: row.Person.Organizations,
			LastContactAt: row.Person.LastContactAt,
			DaysOverdue:   row.Person.Cadence.DaysOverdue,
		}
		if row.Person.DisplayName != nil {
			person.DisplayName = *row.Person.DisplayName
		}
		if uri := row.Address.GeoURI; uri != nil {
			if lat, lon, valid := vcard.ParseGeoURI(*uri); valid {
				person.Latitude, person.Longitude, person.PinSource = lat, lon, "saved_point"
				result.People = append(result.People, person)
				continue
			}
		}
		if a.Locality == "" && a.Text() == "" {
			result.Unplaced = append(result.Unplaced, UnplacedPerson{person.MapPerson, "no_town"})
			continue
		}
		pending = append(pending, person)
		addresses = append(addresses, a)
	}
	places, err := geocode.Locate(addresses)
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	for i, p := range places {
		if p.Label == "" {
			result.Unplaced = append(result.Unplaced, UnplacedPerson{pending[i].MapPerson, "town_not_found"})
			continue
		}
		person := pending[i]
		person.Latitude, person.Longitude = p.Latitude, p.Longitude
		person.PinSource, person.MatchedPlace = "town_center", p.Label
		result.People = append(result.People, person)
	}
	w.Header().Set("Cache-Control", "no-store")
	apiwire.WriteJSON(w, http.StatusOK, result)
}

func mapAddress(a store.PersonAddress) (geocode.Address, string) {
	value := func(s *string) string {
		if s == nil {
			return ""
		}
		return strings.TrimSpace(*s)
	}
	address := geocode.Address{
		Locality: value(a.Locality), Region: value(a.Region),
		CountryCode: value(a.CountryCode), CountryName: value(a.CountryName),
		FreeText: value(a.FreeText), StreetAddress: value(a.StreetAddress),
	}
	street := address.StreetAddress
	if address.Locality == "" {
		street = address.Text()
	}
	var fields []string
	for _, s := range []string{
		value(a.PostOfficeBox), value(a.ExtendedAddress), street,
		address.Locality, strings.TrimSpace(address.Region + " " + value(a.PostalCode)),
		cmp.Or(address.CountryName, address.CountryCode),
	} {
		if s != "" {
			fields = append(fields, s)
		}
	}
	// The store can synthesize original_value from structured fields or metadata.
	original := strings.TrimSpace(a.OriginalValue)
	label := value(a.Label)
	if len(fields) == 0 && !slices.Contains([]string{label, value(a.GeoURI), value(a.PlaceURI), value(a.ExtendedComponents)}, original) {
		address.OriginalValue = original
	}
	return address, cmp.Or(strings.Join(fields, ", "), label, address.OriginalValue)
}
