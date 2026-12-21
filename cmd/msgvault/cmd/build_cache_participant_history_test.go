package cmd

import (
	"database/sql"
	"regexp"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/dbtest"
)

// Each pair sends and receives on WhatsApp. The last pair has Signal
// identifiers instead, and one extra WhatsApp participant has no messages.
func participantHistoryDB(tb testing.TB, pairs, background int) *sql.DB {
	tb.Helper()
	fixture := dbtest.NewTestDB(tb, "../../../internal/store/schema.sql")
	sourceID := fixture.AddSource(dbtest.SourceOpts{Type: "whatsapp", Identifier: "fixture"})
	db := fixture.DB
	exec := func(query string, args ...any) {
		tb.Helper()
		_, err := db.ExecContext(tb.Context(), query, args...)
		require.NoError(tb, err)
	}
	conversationID := fixture.AddConversation(dbtest.ConversationOpts{SourceID: sourceID})
	const sequence = `WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<?)`
	exec(sequence+`
		INSERT INTO participants(id,phone_number) SELECT n,printf('+120255501%02d',n) FROM ids`, 2*pairs+1)
	exec(`INSERT INTO participant_identifiers(participant_id,identifier_type,identifier_value)
		SELECT id,'slack','U'||id FROM participants
		UNION ALL SELECT id,CASE WHEN id BETWEEN ? AND ? THEN 'signal' ELSE 'whatsapp' END,phone_number
		FROM participants`, 2*pairs-1, 2*pairs)
	if background > 0 {
		exec(sequence+`
			INSERT INTO messages(conversation_id,source_id,message_type,sender_id)
			SELECT ?,?,'whatsapp',1 FROM ids`, background, conversationID, sourceID)
	}
	exec(`INSERT INTO messages(conversation_id,source_id,message_type,sender_id)
		SELECT ?,?,'whatsapp',id FROM participants WHERE id%2=1 AND id<=?`, conversationID, sourceID, 2*pairs)
	exec(`INSERT INTO message_recipients(message_id,participant_id,recipient_type)
		SELECT id,sender_id+1,'to' FROM messages`)
	return db
}

func TestCacheNativeParticipantHistory(t *testing.T) {
	db := participantHistoryDB(t, 2, 0)
	for _, tc := range []struct {
		name, query, projection string
		historyChecks           int
		want                    map[int]string
	}{
		{"identifiers", participantIdentifierExportQuery(false), "participant_id, identifier_type || ':' || identifier_value", 2,
			map[int]string{1: "whatsapp:+12025550101", 2: "whatsapp:+12025550102"}},
		{"participants", participantExportQuery(false), "id, COALESCE(phone_number, '')", 3,
			map[int]string{1: "+12025550101", 2: "+12025550102", 3: "", 4: "", 5: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := db.QueryContext(t.Context(), "SELECT "+tc.projection+" FROM ("+tc.query+")")
			require.NoError(t, err)
			defer func() { require.NoError(t, rows.Close()) }()
			got := make(map[int]string)
			for rows.Next() {
				var id int
				var value string
				require.NoError(t, rows.Scan(&id, &value))
				require.NotContains(t, got, id)
				got[id] = value
			}
			require.NoError(t, rows.Err())
			assert.Equal(t, tc.want, got)

			plan := dbtest.ExplainQueryPlan(t, db, tc.query)
			sender := regexp.MustCompile(`SEARCH native_message USING .*\(sender_id=\?`)
			recipient := regexp.MustCompile(`SEARCH native_recipient USING .*\(participant_id=\?`)
			assert.Len(t, sender.FindAllString(plan, -1), tc.historyChecks, "%s", plan)
			assert.Len(t, recipient.FindAllString(plan, -1), tc.historyChecks, "%s", plan)
			assert.NotRegexp(t, `SCAN native_message|SEARCH native_message USING .*\(source_id=\?`, plan)
		})
	}
}

func BenchmarkCacheNativeParticipantHistory(b *testing.B) {
	db := participantHistoryDB(b, 20, 50000)
	for _, tc := range []struct {
		name, query string
		want        int
	}{
		{"identifiers", participantIdentifierExportQuery(false), 38},
		{"participants", participantExportQuery(false), 41},
	} {
		b.Run(tc.name, func(b *testing.B) {
			run := func() {
				rows, err := db.QueryContext(b.Context(), tc.query)
				require.NoError(b, err)
				defer func() { require.NoError(b, rows.Close()) }()
				count := 0
				for rows.Next() {
					count++
				}
				require.NoError(b, rows.Err())
				require.Equal(b, tc.want, count)
			}
			for b.Loop() {
				run()
			}
		})
	}
}
