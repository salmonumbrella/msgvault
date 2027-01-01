package geocode

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
	"golang.org/x/time/rate"
)

type PostalAddress struct {
	Address

	Display, Query      string
	Latitude, Longitude float64
	Saved               bool
}

func MapAddress(a store.PersonAddress) PostalAddress {
	value := func(s *string) string {
		if s == nil {
			return ""
		}
		return strings.TrimSpace(*s)
	}
	address := Address{
		Locality: value(a.Locality), Region: value(a.Region),
		CountryCode: value(a.CountryCode), CountryName: value(a.CountryName),
		FreeText: value(a.FreeText), StreetAddress: value(a.StreetAddress),
	}
	street := address.StreetAddress
	if address.Locality == "" {
		street = address.Text()
	}
	join := func(parts ...string) string {
		return strings.Join(slices.DeleteFunc(parts, func(part string) bool { return part == "" }), ", ")
	}
	// Keep display-only fields out of the text sent to the server.
	query := join(street, address.Locality, strings.TrimSpace(address.Region+" "+value(a.PostalCode)), cmp.Or(address.CountryName, address.CountryCode))
	display := join(value(a.PostOfficeBox), value(a.ExtendedAddress), query)
	// The store can synthesize original_value from structured fields or metadata.
	original := strings.TrimSpace(a.OriginalValue)
	label := value(a.Label)
	if display == "" && !slices.Contains([]string{label, value(a.GeoURI), value(a.PlaceURI), value(a.ExtendedComponents)}, original) {
		address.OriginalValue = original
	}
	result := PostalAddress{Address: address, Display: cmp.Or(display, label, address.OriginalValue)}
	if a.GeoURI != nil {
		result.Latitude, result.Longitude, result.Saved = vcard.ParseGeoURI(*a.GeoURI)
	}
	if !result.Saved && (address.Locality != "" || address.Text() != "") {
		result.Query = cmp.Or(query, address.OriginalValue)
	}
	return result
}

type Lookup struct {
	server, agent string
	client        http.Client
	limiter       *rate.Limiter
}

func NewLookup(server, agent string) *Lookup {
	client := http.Client{
		Timeout:       10 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if strings.HasPrefix(server, "http:") {
		// A proxy would receive the full address in cleartext.
		direct := &http.Transport{}
		if base, ok := http.DefaultTransport.(*http.Transport); ok {
			direct = base.Clone()
			direct.Proxy = nil
		}
		client.Transport = direct
	}
	return &Lookup{server: server, agent: agent, limiter: rate.NewLimiter(rate.Every(time.Second), 1), client: client}
}

func currentQueries(ctx context.Context, st *store.Store) (map[string]bool, error) {
	rows, err := st.MapPeopleContext(ctx)
	if err != nil {
		return nil, err
	}
	queries := make(map[string]bool)
	for _, row := range rows {
		if q := MapAddress(row.Address).Query; q != "" {
			queries[q] = true
		}
	}
	return queries, nil
}

func (l *Lookup) Run(ctx context.Context, st *store.Store, beginWrite func(context.Context) (func(), bool)) error {
	write := func(fn func() error) error {
		release, ok := beginWrite(ctx)
		if !ok {
			return errors.New("operation gate unavailable for map geocoding")
		}
		defer release()
		return fn()
	}
	queries, err := currentQueries(ctx, st)
	if err != nil {
		return err
	}
	answers, err := st.GeocodeAnswersContext(ctx)
	if err != nil {
		return err
	}
	for q, a := range answers {
		if !queries[q] {
			if err := write(func() error { return st.DeleteGeocodeAnswerContext(ctx, q) }); err != nil {
				return err
			}
		} else if a.Server == l.server && (a.Latitude != nil || time.Since(a.LookedUpAt) < 7*24*time.Hour) {
			delete(queries, q)
		}
	}
	if l.server == "" {
		return nil
	}
	var firstErr error
	for q := range queries {
		current, err := currentQueries(ctx, st)
		if err != nil {
			return err
		} else if !current[q] {
			continue
		}
		if err := l.limiter.Wait(ctx); err != nil {
			return fmt.Errorf("wait for geocoder: %w", err)
		}
		a, err := l.search(ctx, q)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		a.Server, a.LookedUpAt = l.server, time.Now()
		if err := write(func() error { return st.SaveGeocodeAnswerContext(ctx, q, a) }); err != nil {
			return err
		}
	}
	return firstErr
}
