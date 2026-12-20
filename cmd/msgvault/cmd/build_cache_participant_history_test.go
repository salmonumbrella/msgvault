package cmd

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/dbtest"
)

// Each odd participant sends to the next even participant. Slack identifiers
// require independent native evidence, which the last pair lacks for Signal.
func participantHistoryStore(tb testing.TB, pairs, background int) *store.Store {
	tb.Helper()
	s, err := store.OpenForTest(tb.Context(), filepath.Join(tb.TempDir(), "history.db"))
	require.NoError(tb, err)
	tb.Cleanup(func() { require.NoError(tb, s.Close()) })
	require.NoError(tb, s.InitSchema())
	exec := func(query string, args ...any) {
		tb.Helper()
		_, err := s.DB().ExecContext(tb.Context(), query, args...)
		require.NoError(tb, err)
	}
	exec("INSERT INTO sources(id,source_type,identifier) VALUES(1,'whatsapp','fixture')")
	exec("INSERT INTO conversations(id,source_id,conversation_type) VALUES(1,1,'group_chat')")
	exec(`WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<?)
		INSERT INTO participants(id,phone_number) SELECT n,printf('+120255501%02d',n) FROM ids`, 2*pairs)
	exec(`INSERT INTO participant_identifiers(participant_id,identifier_type,identifier_value)
		SELECT id,'slack','U'||id FROM participants
		UNION ALL SELECT id,CASE WHEN id>? THEN 'signal' ELSE 'whatsapp' END,phone_number FROM participants`, 2*pairs-2)
	if background > 0 {
		exec(`WITH RECURSIVE ids(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM ids WHERE n<?)
			INSERT INTO messages(conversation_id,source_id,message_type,sender_id)
			SELECT 1,1,'whatsapp',1 FROM ids`, background)
	}
	exec(`INSERT INTO messages(conversation_id,source_id,message_type,sender_id)
		SELECT 1,1,'whatsapp',id FROM participants WHERE id%2=1`)
	exec(`INSERT INTO message_recipients(message_id,participant_id,recipient_type)
		SELECT id,sender_id+1,'to' FROM messages`)
	return s
}

func TestCacheNativeParticipantHistory(t *testing.T) {
	s := participantHistoryStore(t, 2, 0)
	for _, tc := range []struct {
		name, query, projection string
		want                    map[int]string
	}{
		{"identifiers", participantIdentifierExportQuery(false), "participant_id, identifier_type || ':' || identifier_value",
			map[int]string{1: "whatsapp:+12025550101", 2: "whatsapp:+12025550102"}},
		{"participants", participantExportQuery(false), "id, COALESCE(phone_number, '')",
			map[int]string{1: "+12025550101", 2: "+12025550102", 3: "", 4: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := s.DB().QueryContext(t.Context(), "SELECT "+tc.projection+" FROM ("+tc.query+")")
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

			plan := dbtest.ExplainQueryPlan(t, s.DB(), tc.query)
			assert.Regexp(t, `SEARCH native_message USING .*\(sender_id=\?`, plan)
			assert.Regexp(t, `SEARCH native_recipient USING .*\(participant_id=\?`, plan)
		})
	}
}

func BenchmarkCacheNativeParticipantHistory(b *testing.B) {
	s := participantHistoryStore(b, 20, 50000)
	for _, tc := range []struct {
		name, query string
		want        int
	}{
		{"identifiers", participantIdentifierExportQuery(false), 38},
		{"participants", participantExportQuery(false), 40},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				rows, err := s.DB().QueryContext(b.Context(), tc.query)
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
