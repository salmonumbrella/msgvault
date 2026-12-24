package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestPersonObservationPlan(t *testing.T) {
	st := openTestStore(t)
	query, args := st.personObservationsQuery(t.Context(), 1)
	plan := explainPlan(t, st, query, args...)
	assert.Contains(t, plan, "SEARCH m USING INTEGER PRIMARY KEY")
}
