package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestGeocodeAnswers(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	const query = "14 Example Row"
	a := store.GeocodeAnswer{Server: "https://one.example", Latitude: new(0.0), Longitude: new(-1.12345678), LookedUpAt: time.Now().UTC().Truncate(time.Microsecond)}
	for range 2 {
		require.NoError(t, st.SaveGeocodeAnswerContext(ctx, query, a))
		answers, err := st.GeocodeAnswersContext(ctx)
		require.NoError(t, err)
		got := answers[query]
		got.LookedUpAt = got.LookedUpAt.UTC()
		assert.Equal(t, a, got)
		a = store.GeocodeAnswer{Server: "https://two.example", LookedUpAt: a.LookedUpAt.Add(time.Hour)}
	}
	require.NoError(t, st.DeleteGeocodeAnswerContext(ctx, query))
	answers, err := st.GeocodeAnswersContext(ctx)
	require.NoError(t, err)
	assert.Empty(t, answers)
}
