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
	assert.Contains(t, plan, "idx_messages_sender")
	assert.True(t, strings.Contains(plan, "idx_message_recipients_participant"), plan)
}
