package directory

import (
	"context"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/api/apiwire"
	"go.kenn.io/msgvault/internal/geocode"
	"go.kenn.io/msgvault/internal/store"
)

type MapStore interface {
	GeocodeAnswersContext(ctx context.Context) (map[string]store.GeocodeAnswer, error)
	MapPeopleContext(ctx context.Context) ([]store.MapPersonRow, error)
}

type MapPerson struct {
	ID          int64  `json:"id"`
	DisplayName string `json:"display_name"`
	Address     string `json:"address"`
}

type PlacedPerson struct {
	MapPerson

	Latitude     float64 `json:"latitude"`
	Longitude    float64 `json:"longitude"`
	PinSource    string  `json:"pin_source" enum:"saved_point,geocoder,town_center" doc:"saved_point uses coordinates saved with the address; geocoder uses the point returned by the server in geocoder_host; town_center uses the center of the matched town"`
	MatchedPlace string  `json:"matched_place,omitzero" doc:"Matched town, region, and country; present only when pin_source is town_center"`
}

type UnplacedPerson struct {
	MapPerson

	Reason string `json:"reason" enum:"no_town,town_not_found,lookup_pending,lookup_not_found" doc:"no_town means the address has no town or address text to read; town_not_found means no single town could be matched. A one-line address needs its region or country at the end or in its own field. With address lookups on, two reasons replace town_not_found: lookup_pending means the server in geocoder_host has not answered for this address yet; lookup_not_found means it found no match"`
}

type MapPeopleResponse struct {
	GeocoderHost string           `json:"geocoder_host,omitzero" doc:"Server that receives saved postal addresses to look up; absent when address lookups are off"`
	People       []PlacedPerson   `json:"people"`
	Unplaced     []UnplacedPerson `json:"unplaced"`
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
	var answers map[string]store.GeocodeAnswer
	if s.Config != nil {
		result.GeocoderHost = s.Config.Map.GeocoderHost()
	}
	if result.GeocoderHost != "" {
		answers, err = st.GeocodeAnswersContext(r.Context())
		if err != nil {
			s.writePersonError(w, err)
			return
		}
	}
	var pending []UnplacedPerson
	var addresses []geocode.Address
	for _, row := range rows {
		a := geocode.MapAddress(row.Address)
		person := MapPerson{ID: row.Address.PersonID, DisplayName: row.DisplayName, Address: a.Display}
		if a.Saved {
			result.People = append(result.People, PlacedPerson{MapPerson: person, Latitude: a.Latitude, Longitude: a.Longitude, PinSource: "saved_point"})
			continue
		}
		if a.Query == "" {
			result.Unplaced = append(result.Unplaced, UnplacedPerson{person, "no_town"})
			continue
		}
		reason := "town_not_found"
		if result.GeocoderHost != "" {
			reason = "lookup_pending"
			if answer, ok := answers[a.Query]; ok && answer.Server == s.Config.Map.GeocoderURL {
				if answer.Latitude != nil && answer.Longitude != nil {
					result.People = append(result.People, PlacedPerson{MapPerson: person, Latitude: *answer.Latitude, Longitude: *answer.Longitude, PinSource: "geocoder"})
					continue
				}
				reason = "lookup_not_found"
			}
		}
		pending = append(pending, UnplacedPerson{person, reason})
		addresses = append(addresses, a.Address)
	}
	places, err := geocode.Locate(addresses)
	if err != nil {
		s.writePersonError(w, err)
		return
	}
	for i, p := range places {
		if p.Label == "" {
			result.Unplaced = append(result.Unplaced, pending[i])
			continue
		}
		result.People = append(result.People, PlacedPerson{pending[i].MapPerson, p.Latitude, p.Longitude, "town_center", p.Label})
	}
	w.Header().Set("Cache-Control", "no-store")
	apiwire.WriteJSON(w, http.StatusOK, result)
}
