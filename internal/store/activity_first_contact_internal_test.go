package store

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFirstSeenCoverageUsesSenderIndex(t *testing.T) {
	st := openTestStore(t)
	query, args := st.firstSeenCoverageQuery(1)
	plan := explainPlan(t, st, query, args...)
	assert.Equal(t, 2, strings.Count(plan, "USING INDEX idx_messages_sender (sender_id=?)"), plan)
}
