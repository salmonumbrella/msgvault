package store

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLoopLookupPlans(t *testing.T) {
	st := openTestStore(t)
	for _, q := range []LoopQuery{{PersonID: 1}, {ParticipantIDs: []int64{1, 2}}} {
		query, args := st.loopConversationQuery(q)
		plan := explainPlan(t, st, query, args...)
		assert.NotContains(t, plan, "idx_messages_sender")
		assert.Regexp(t, `SEARCH pm [^\n]*\(conversation_id=\?`, plan)
	}
	plan := explainPlan(t, st, fmt.Sprintf(loopMessageDetailsSQL, "?"), 1)
	assert.Regexp(t, `SEARCH mr [^\n]*\(message_id=\?`, plan)
	assert.NotContains(t, plan, "idx_message_recipients_participant")
}
