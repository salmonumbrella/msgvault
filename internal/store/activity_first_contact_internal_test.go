//go:build cgo

package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/testutil/dbtest"
)

func TestFirstSeenReactionPlan(t *testing.T) {
	st := openTestStore(t)
	ctx := t.Context()
	actor, err := st.EnsureParticipant("actor@example.test", "Actor", "example.test")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipant(actor)
	require.NoError(t, err)
	// A single source with many messages and one prolific reactor.
	_, err = st.db.ExecContext(ctx, `
 INSERT INTO sources(id,source_type,identifier) VALUES(1,'matrix','archive');
 INSERT INTO conversations(id,source_id,conversation_type) VALUES(1,1,'direct_chat');
 WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<500)
 INSERT INTO messages(source_id,conversation_id,source_message_id,message_type,sent_at)
 SELECT 1,1,i,'chat','2025-01-01' FROM n;
 INSERT INTO reactions(message_id,participant_id,reaction_type,reaction_value,created_at)
 SELECT id,?,'emoji','heart','2025-01-02' FROM messages LIMIT 50;
 INSERT INTO participants(id,display_name) SELECT id+100,'Other' FROM messages LIMIT 10;
 INSERT INTO person_participants(person_id,participant_id)
 SELECT ?,id FROM participants WHERE id>100;
 ANALYZE`, actor, person.ID)
	require.NoError(t, err)
	plan := dbtest.ExplainQueryPlan(t, st.db.DB, st.firstSeenReactionQuery(), person.ID, person.ID)
	assert.NotRegexp(t, `SCAN (p|opp)\b`, plan)
	assert.Regexp(t, `(?s)(SEARCH|SCAN) pp .*?SEARCH r USING INDEX idx_reactions_participant .*?SEARCH m USING INTEGER PRIMARY KEY`, plan)
}
