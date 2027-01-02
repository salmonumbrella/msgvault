package geocode

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestGeocoderSearch(t *testing.T) {
	a := MapAddress(store.PersonAddress{StreetAddress: new("14 Example Row"), Locality: new("Lisbon"), Region: new("Lisbon"), PostalCode: new("1000"), CountryCode: new("PT"), Label: new("Home"), ExtendedAddress: new("Flat 2"), PostOfficeBox: new("Box 3")})
	const query = "14 Example Row, Lisbon, Lisbon 1000, PT"
	require.Equal(t, query, a.Query)
	for _, tc := range []struct {
		status int
		body   string
	}{
		{200, "[]"}, {200, "null"}, {200, "bad"}, {200, `[{"lat":"38,9","lon":"12"}]`}, {200, `[{"lat":"38","lon":"12;x"}]`}, {200, `[{"lat":"91","lon":"0"}]`}, {503, query}, {302, ""},
	} {
		t.Run(fmt.Sprint(tc.status, tc.body), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/base/search", r.URL.Path)
				assert.Equal(t, "test-agent", r.UserAgent())
				assert.Equal(t, "format=jsonv2&limit=1&q=14+Example+Row%2C+Lisbon%2C+Lisbon+1000%2C+PT", r.URL.RawQuery)
				w.Header().Set("Location", "/redirect")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			l := NewLookup(srv.URL+"/base", "test-agent")
			answer, err := l.search(t.Context(), a.Query)
			if tc.body == "[]" {
				require.NoError(t, err)
				assert.Nil(t, answer.Latitude)
				return
			}
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "Example")
		})
	}
	t.Run("transport error", func(t *testing.T) {
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		_, err := NewLookup(srv.URL, "test").search(t.Context(), a.Query)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "Example")
		assert.NotContains(t, err.Error(), srv.URL)
	})
}

type searchTransport func(*http.Request) (*http.Response, error)

func (f searchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cancelReader struct{ cancel context.CancelFunc }

func (r cancelReader) Read([]byte) (int, error) {
	r.cancel()
	return 0, io.ErrUnexpectedEOF
}

func TestGeocoderSearchCancellation(t *testing.T) {
	for _, phase := range []string{"transport", "body"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			l := NewLookup("https://geo.example", "test")
			l.client.Transport = searchTransport(func(r *http.Request) (*http.Response, error) {
				if phase == "transport" {
					cancel()
					assert.ErrorIs(t, r.Context().Err(), context.Canceled)
					return nil, io.ErrUnexpectedEOF
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(cancelReader{cancel})}, nil
			})
			_, err := l.search(ctx, "Example Street")
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

func TestGeocoderPass(t *testing.T) {
	st := storetest.New(t).Store
	for i, street := range []string{"First Street", "First Street", "Second Street"} {
		name := fmt.Sprintf("Example %d", i)
		_, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: name, Address: street})
		require.NoError(t, err)
	}
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l := NewLookup("https://geo.example", "test")
		beginWrite := func(ctx context.Context) (func(), bool) { return func() {}, ctx.Err() == nil }
		var calls []time.Time
		var failed string
		body := "[]"
		l.client.Transport = searchTransport(func(r *http.Request) (*http.Response, error) {
			calls = append(calls, time.Now())
			if len(calls) == 1 {
				failed = r.URL.Query().Get("q")
				return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		require.ErrorContains(t, l.Run(ctx, st, beginWrite), "503")
		require.Len(t, calls, 2)
		answers, err := st.GeocodeAnswersContext(ctx)
		require.NoError(t, err)
		require.Len(t, answers, 1)
		require.NotContains(t, answers, failed)
		require.NoError(t, l.Run(ctx, st, beginWrite))
		require.Len(t, calls, 3)
		for i := 1; i < len(calls); i++ {
			assert.GreaterOrEqual(t, calls[i].Sub(calls[i-1]), time.Second)
		}
		time.Sleep(7*24*time.Hour - time.Since(calls[1]) - time.Second)
		require.NoError(t, l.Run(ctx, st, beginWrite))
		require.Len(t, calls, 3)
		time.Sleep(time.Second)
		require.NoError(t, l.Run(ctx, st, beginWrite))
		require.Len(t, calls, 4)

		// A new server gets one request per distinct address, then reuses its matches.
		l.server = "https://other.example"
		body = `[{"lat":"38.1","lon":"-9.2"}]`
		require.NoError(t, l.Run(ctx, st, beginWrite))
		require.Len(t, calls, 6)
		require.NoError(t, l.Run(ctx, st, beginWrite))
		require.Len(t, calls, 6)

		// Switch back and remove the other address while the first request is in flight.
		rows, err := st.MapPeopleContext(ctx)
		require.NoError(t, err)
		require.Len(t, rows, 3)
		l.server = "https://geo.example"
		editCalls := 0
		var removed string
		l.client.Transport = searchTransport(func(r *http.Request) (*http.Response, error) {
			editCalls++
			if editCalls == 1 {
				for _, row := range rows {
					a := row.Address
					if q := MapAddress(a).Query; q != r.URL.Query().Get("q") {
						removed = q
						require.NoError(t, st.SupersedePersonAddressContext(ctx, a.PersonID, a.Envelope.ID, nil))
					}
				}
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("[]"))}, nil
		})
		require.NoError(t, l.Run(ctx, st, beginWrite))
		require.Equal(t, 1, editCalls)

		// With lookups off, discard the answer for the removed address.
		l.server = ""
		require.NoError(t, l.Run(ctx, st, beginWrite))
		answers, err = st.GeocodeAnswersContext(ctx)
		require.NoError(t, err)
		assert.NotContains(t, answers, removed)
	})
}

func TestGeocoderProxy(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "[]")
	}))
	defer server.Close()
	var connects atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodConnect, r.Method)
		connects.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	defer proxy.Close()
	u, err := url.Parse(proxy.URL)
	require.NoError(t, err)
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	base, ok := original.(*http.Transport)
	require.True(t, ok)
	tr := base.Clone()
	defer tr.CloseIdleConnections()
	tr.Proxy = http.ProxyURL(u)
	http.DefaultTransport = tr
	_, err = NewLookup(server.URL, "test").search(t.Context(), "Example Street")
	require.NoError(t, err)
	secure := strings.Replace(server.URL, "http:", "https:", 1)
	_, err = NewLookup(secure, "test").search(t.Context(), "Example Street")
	require.Error(t, err)
	assert.EqualValues(t, 1, connects.Load())
}
