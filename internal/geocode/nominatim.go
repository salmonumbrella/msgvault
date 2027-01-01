package geocode

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

func (l *Lookup) search(ctx context.Context, query string) (store.GeocodeAnswer, error) {
	var a store.GeocodeAnswer
	endpoint := l.server + "/search?format=jsonv2&limit=1&q=" + url.QueryEscape(query)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return a, errors.New("geocoder_url cannot be used to build a request")
	}
	req.Header.Set("User-Agent", l.agent)
	resp, err := l.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return a, ctx.Err()
		}
		// Transport errors include the request URL and thus the address.
		return a, errors.New("could not reach the geocoder")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return a, fmt.Errorf("geocoder returned HTTP %d", resp.StatusCode)
	}
	const maxBody = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil && ctx.Err() != nil {
		return a, ctx.Err()
	}
	var hits []struct {
		Lat string `json:"lat"`
		Lon string `json:"lon"`
	}
	if err != nil || len(data) > maxBody || json.Unmarshal(data, &hits) != nil || hits == nil {
		return a, errors.New("geocoder did not return Nominatim search results")
	}
	if len(hits) == 0 {
		return a, nil
	}
	h := hits[0]
	lat, lon, ok := vcard.ParseGeoURI("geo:" + h.Lat + "," + h.Lon)
	if !ok || strings.ContainsAny(h.Lat+h.Lon, ",;") {
		return a, errors.New("geocoder returned invalid coordinates")
	}
	a.Latitude, a.Longitude = &lat, &lon
	return a, nil
}
