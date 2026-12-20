package cmd

import (
	"database/sql"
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
	exec("INSERT INTO conversations(id,source_id,conversation_type) VALUES(1,?,'group_chat')", sourceID)
	exec(`WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<?)
		INSERT INTO participants(id,phone_number) SELECT n,printf('+120255501%02d',n) FROM ids`, 2*pairs+1)
	exec(`INSERT INTO participant_identifiers(participant_id,identifier_type,identifier_value)
		SELECT id,'slack','U'||id FROM participants
		UNION ALL SELECT id,CASE WHEN id BETWEEN ? AND ? THEN 'signal' ELSE 'whatsapp' END,phone_number
		FROM participants`, 2*pairs-1, 2*pairs)
	if background > 0 {
		exec(`WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<?)
			INSERT INTO messages(conversation_id,source_id,message_type,sender_id)
			SELECT 1,?,'whatsapp',1 FROM ids`, background, sourceID)
	}
	exec(`INSERT INTO messages(conversation_id,source_id,message_type,sender_id)
		SELECT 1,?,'whatsapp',id FROM participants WHERE id%2=1 AND id<=?`, sourceID, 2*pairs)
	exec(`INSERT INTO message_recipients(message_id,participant_id,recipient_type)
		SELECT id,sender_id+1,'to' FROM messages`)
	return db
}

func TestCacheNativeParticipantHistory(t *testing.T) {
	db := participantHistoryDB(t, 2, 0)
	for _, tc := range []struct {
		name, query, projection string
		want                    map[int]string
	}{
		{"identifiers", participantIdentifierExportQuery(false), "participant_id, identifier_type || ':' || identifier_value",
			map[int]string{1: "whatsapp:+12025550101", 2: "whatsapp:+12025550102"}},
		{"participants", participantExportQuery(false), "id, COALESCE(phone_number, '')",
			map[int]string{1: "+12025550101", 2: "+12025550102", 3: "", 4: "", 5: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := db.QueryContext(t.Context(), "SELECT "+tc.projection+" FROM ("+tc.query+")")
			require.NoError(t, err)
			defer rows.Close()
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
			assert.Regexp(t, `SEARCH native_message USING .*\(sender_id=\?`, plan)
			assert.Regexp(t, `SEARCH native_recipient USING .*\(participant_id=\?`, plan)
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
			for b.Loop() {
				rows, err := db.QueryContext(b.Context(), tc.query)
				require.NoError(b, err)
				count := 0
				for rows.Next() {
					count++
				}
				require.NoError(b, rows.Err())
				require.NoError(b, rows.Close())
				require.Equal(b, tc.want, count)
			}
		})
	}
}
