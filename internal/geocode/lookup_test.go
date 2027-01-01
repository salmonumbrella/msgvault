package geocode

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/scheduler"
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
}

func TestGeocoderTransportError(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	_, err := NewLookup(srv.URL, "test").search(t.Context(), "Private Street")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "Private")
	assert.NotContains(t, err.Error(), srv.URL)
}

type searchTransport func(*http.Request) (*http.Response, error)

func (f searchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGeocoderPass(t *testing.T) {
	st := storetest.New(t).Store
	for i := range 32 {
		name := fmt.Sprintf("Example %d", i)
		_, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: name, Address: name + " Street"})
		require.NoError(t, err)
	}
	require.NoError(t, st.SaveGeocodeAnswerContext(t.Context(), "obsolete", store.GeocodeAnswer{Server: "old", LookedUpAt: time.Now()}))
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		l := NewLookup("https://geo.example", "test")
		var calls []time.Time
		status := 503
		l.client.Transport = searchTransport(func(*http.Request) (*http.Response, error) {
			calls = append(calls, time.Now())
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("[]"))}, nil
		})
		require.ErrorContains(t, l.Run(ctx, st), "503")
		answers, err := st.GeocodeAnswersContext(ctx)
		require.NoError(t, err)
		require.Empty(t, answers)
		status = 200
		sched := scheduler.New(nil)
		require.NoError(t, sched.AddJob(scheduler.Job{Name: "lookup", MaxRuntime: 30 * time.Second, Preemptible: true, Background: true, Run: func(ctx context.Context) error { return l.Run(ctx, st) }}))
		sched.Start()
		defer func() { <-sched.Stop().Done() }()
		require.NoError(t, sched.TriggerJob("lookup"))
		time.Sleep(time.Minute)
		require.Len(t, calls, 33)
		for i := 1; i < len(calls); i++ {
			assert.GreaterOrEqual(t, calls[i].Sub(calls[i-1]), time.Second)
		}
		assert.Empty(t, sched.JobStatus()[0].LastError)
		time.Sleep(7*24*time.Hour - time.Since(calls[1]) - time.Second)
		require.NoError(t, l.Run(ctx, st))
		require.Len(t, calls, 33)
		time.Sleep(time.Second)
		require.NoError(t, l.Run(ctx, st))
		assert.Len(t, calls, 34)
	})
}
