package geocode

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

// SearchError describes a geocoder failure without including the request URL,
// address, or response body, so the daemon can log it.
type SearchError string

func (e SearchError) Error() string { return string(e) }

func (l *Lookup) search(ctx context.Context, query string) (store.GeocodeAnswer, error) {
	var a store.GeocodeAnswer
	endpoint := l.server + "/search?format=jsonv2&limit=1&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return a, SearchError("geocoder_url cannot be used to build a request")
	}
	req.Header.Set("User-Agent", l.agent)
	resp, err := l.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return a, ctx.Err()
		}
		// Transport errors include the request URL and thus the address.
		return a, SearchError("could not reach the geocoder")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return a, SearchError(fmt.Sprintf("geocoder returned HTTP %d", resp.StatusCode))
	}
	var hits []struct {
		Lat string `json:"lat"`
		Lon string `json:"lon"`
	}
	err = json.UnmarshalRead(io.LimitReader(resp.Body, 1<<20), &hits)
	if err != nil && ctx.Err() != nil {
		return a, ctx.Err()
	}
	if err != nil || hits == nil {
		return a, SearchError("geocoder did not return Nominatim search results")
	}
	if len(hits) == 0 {
		return a, nil
	}
	h := hits[0]
	lat, lon, ok := vcard.ParseGeoURI("geo:" + h.Lat + "," + h.Lon)
	if !ok || strings.ContainsAny(h.Lat+h.Lon, ",;") {
		return a, SearchError("geocoder returned invalid coordinates")
	}
	a.Latitude, a.Longitude = &lat, &lon
	return a, nil
}
