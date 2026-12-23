package discord

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

const exportedCall = `{"id":"333","type":"Call","author":{"id":"111","name":"Alex"},"timestamp":"2026-01-01T00:00:00Z","callEndedTimestamp":"2026-01-01T00:05:00Z"}`
const nativeCall = `{"id":"333","type":3,"timestamp":"2026-01-01T00:00:00Z","channel_id":"222","author":{"id":"111","username":"Alex"},"mentions":[{"id":"444","username":"Sam"},{"id":"555","username":"Pat"}],"call":{"participants":["111","444","666"],"ended_timestamp":"2026-01-01T00:05:00Z"}}`

func callFixture(t *testing.T, data string) string {
	t.Helper()
	return testutil.WriteFile(t, t.TempDir(), "calls.json", []byte(data))
}

func TestImportCallsExporter(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	unknown := `{"id":"334","type":"Call","author":{"id":"444","name":"Sam"},"content":"lasted 0 minutes","callEndedTimestamp":null}`
	file := callFixture(t, `{"messages":[{"type":"Default","author":{"id":"444","name":"Sam"}},`+exportedCall+`,`+unknown+`],"channel":{"id":"222","type":"DirectTextChat"}}`)
	summary, err := ImportCalls(ctx, st, "111", file)
	require.NoError(t, err)
	assert.EqualValues(t, 2, summary.MessagesAdded)
	stored, err := st.StoredMessagesContext(ctx, summary.SourceID, "discord_chat_exporter_json", []string{"333", "334"})
	require.NoError(t, err)
	require.Len(t, stored, 2)
	first := stored["333"]
	assert.Equal(t, "discord_call", first.MessageType)
	assert.True(t, first.SourceIsFromMe.Bool)
	assert.False(t, stored["334"].SourceIsFromMe.Bool)
	assert.False(t, stored["334"].SentAt.Valid)
	assert.JSONEq(t, exportedCall, string(first.Raw))
	assert.Equal(t, unknown, string(stored["334"].Raw))
	assert.Equal(t, "2026-01-01T00:00:00Z", first.SentAt.Time.UTC().Format(time.RFC3339))
	body, err := st.GetMessageBodyText(ctx, first.ID)
	require.NoError(t, err)
	assert.Equal(t, "Alex started a call.\nEnded: 2026-01-01T00:05:00Z", body)
	body, err = st.GetMessageBodyText(ctx, stored["334"].ID)
	require.NoError(t, err)
	assert.Equal(t, "Sam started a call.", body)
	var channel, kind string
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT source_conversation_id,conversation_type FROM conversations`).Scan(&channel, &kind))
	assert.Equal(t, "222", channel)
	assert.Equal(t, "direct_chat", kind)
	var n int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT count(*) FROM message_recipients WHERE recipient_type='to'`).Scan(&n))
	assert.Equal(t, 1, n)
	var recipient string
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT pi.identifier_value FROM message_recipients mr JOIN participant_identifiers pi ON pi.participant_id=mr.participant_id WHERE mr.message_id=? AND mr.recipient_type='to'`, first.ID).Scan(&recipient))
	assert.Equal(t, "444", recipient)
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT count(*) FROM messages WHERE CAST(metadata AS TEXT) LIKE '%call_connected_seconds%'`).Scan(&n))
	assert.Zero(t, n)

	for _, tc := range []struct {
		kind, authors string
		want          int
	}{
		{"DirectTextChat", "", 0},
		{"DirectTextChat", `,{"type":"Default","author":{"id":"444"}}`, 1},
		{"DirectTextChat", `,{"type":"Default","author":{"id":"444"}},{"type":"Default","author":{"id":"555"}}`, 0},
		{"DirectGroupTextChat", `,{"type":"Default","author":{"id":"444"}}`, 0},
	} {
		st := testutil.NewTestStore(t)
		file := callFixture(t, `{"channel":{"id":"222","type":"`+tc.kind+`"},"messages":[`+exportedCall+tc.authors+`]}`)
		_, err := ImportCalls(ctx, st, "111", file)
		require.NoError(t, err)
		require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT count(*) FROM message_recipients WHERE recipient_type='to'`).Scan(&n))
		assert.Equal(t, tc.want, n, "%s %s", tc.kind, tc.authors)
	}
}

func TestImportCallsNativeWins(t *testing.T) {
	for _, order := range []string{"native first", "export first"} {
		t.Run(order, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			ctx := t.Context()
			native := callFixture(t, nativeCall)
			export := callFixture(t, `{"channel":{"id":"222","type":"DirectGroupTextChat","name":"Alex"},"messages":[`+exportedCall+`]}`)
			first, second := native, export
			if order == "export first" {
				first, second = second, first
			}
			summary, err := ImportCalls(ctx, st, "444", first)
			require.NoError(t, err)
			assert.EqualValues(t, 1, summary.MessagesAdded)
			var kind, title string
			if order == "native first" {
				require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT conversation_type FROM conversations`).Scan(&kind))
				assert.Equal(t, "chat", kind)
			}
			summary, err = ImportCalls(ctx, st, "444", second)
			require.NoError(t, err)
			if order == "native first" {
				assert.EqualValues(t, 1, summary.KeptNative)
			} else {
				assert.EqualValues(t, 1, summary.MessagesUpdated)
			}
			checkNative := func() {
				t.Helper()
				require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT conversation_type,title FROM conversations`).Scan(&kind, &title))
				assert.Equal(t, "group_chat", kind)
				assert.Equal(t, "Alex", title)
				var id int64
				var count int
				require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT min(id),count(*) FROM messages`).Scan(&id, &count))
				assert.Equal(t, 1, count)
				body, raw, err := st.GetMessageBodyAndRawContext(ctx, id)
				require.NoError(t, err)
				assert.JSONEq(t, nativeCall, string(raw))
				assert.Equal(t, "Alex started a call.\nJoined: Alex, Sam, 666\nEnded: 2026-01-01T00:05:00Z", body)
				rows, err := st.DB().QueryContext(ctx, `SELECT pi.identifier_value FROM message_recipients mr JOIN participant_identifiers pi ON pi.participant_id=mr.participant_id WHERE mr.recipient_type='to'`)
				require.NoError(t, err)
				defer func() { require.NoError(t, rows.Close()) }()
				var recipients []string
				for rows.Next() {
					var recipient string
					require.NoError(t, rows.Scan(&recipient))
					recipients = append(recipients, recipient)
				}
				require.NoError(t, rows.Err())
				assert.ElementsMatch(t, []string{"444", "666"}, recipients)
			}
			checkNative()
			summary, err = ImportCalls(ctx, st, "444", native)
			require.NoError(t, err)
			assert.Zero(t, summary.MessagesAdded)
			checkNative()
		})
	}
}

func TestImportCallsPackageDM(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	pkg, err := ImportPackage(ctx, st, packageFixture(t, `[{"ID":"300000000000000001","Contents":"hello"}]`))
	require.NoError(t, err)
	file := callFixture(t, `[`+strings.Replace(nativeCall, "222", "200000000000000001", 1)+`]`)
	summary, err := ImportCalls(ctx, st, "100000000000000001", file)
	require.NoError(t, err)
	assert.Equal(t, pkg.SourceID, summary.SourceID)
	var n int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT count(*) FROM messages m JOIN conversations c ON m.conversation_id=c.id WHERE c.conversation_type='direct_chat' AND c.source_conversation_id='200000000000000001'`).Scan(&n))
	assert.Equal(t, 2, n)
}

func TestImportCallsValidatesBeforeWriting(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	t.Run("leading zero in me", func(t *testing.T) {
		_, err := ImportCalls(t.Context(), st, "0111", callFixture(t, nativeCall))
		require.Error(t, err)
	})
	for _, tc := range []struct{ me, data string }{
		{"111", `{"foo":1}`}, {"111", `[{"foo":1}]`},
		{"0", nativeCall}, {"111", "bad JSON"}, {"111", `[` + nativeCall + `,` + strings.Replace(nativeCall, "666", "bad", 1) + `]`}, {"111", nativeCall + " []"},
	} {
		_, err := ImportCalls(ctx, st, tc.me, callFixture(t, tc.data))
		require.Error(t, err)
	}
	for _, data := range []string{
		`[{"id":"333","channel_id":"222","author":{"id":"111"},"type":0}]`,
		`{"channel":{"id":"222"},"messages":[{"id":"333","author":{"id":"111"},"type":"Default"}]}`,
	} {
		summary, err := ImportCalls(ctx, st, "111", callFixture(t, data))
		require.NoError(t, err)
		assert.Zero(t, summary.MessagesAdded)
	}
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT count(*) FROM sources`).Scan(&count))
	assert.Zero(t, count)
}

func TestImportCallsRecipientFailure(t *testing.T) {
	st := testutil.NewSQLiteTestStore(t)
	ctx := t.Context()
	_, err := st.DB().ExecContext(ctx, `CREATE TRIGGER reject_recipient BEFORE INSERT ON message_recipients
		WHEN NEW.recipient_type='to' BEGIN SELECT RAISE(ABORT, 'recipient rejected'); END`)
	require.NoError(t, err)
	file := callFixture(t, `{"channel":{"id":"222","type":"DirectTextChat"},"messages":[`+exportedCall+`,{"type":"Default","author":{"id":"444"}}]}`)
	_, err = ImportCalls(ctx, st, "111", file)
	require.ErrorContains(t, err, "recipient rejected")
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT count(*) FROM messages").Scan(&count))
	assert.Zero(t, count)
}

func TestImportCallsRecipient(t *testing.T) {
	for _, tc := range []struct{ name, roster, want string }{
		{"native first", `"111"`, "444"},
		{"export first", `"111"`, "444"},
		{"native names another participant", `"111","666"`, "666"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			ctx := t.Context()
			raw := strings.Replace(nativeCall, `"111","444","666"`, tc.roster, 1)
			native := callFixture(t, raw)
			export := `{"channel":{"id":"222","type":"DirectTextChat"},"messages":[` + exportedCall + `]}`
			withPeer := callFixture(t, strings.Replace(export, `[`, `[{"type":"Default","author":{"id":"444","name":"Sam"}},`, 1))
			files := []string{native, withPeer}
			if tc.name == "export first" {
				files[0], files[1] = files[1], files[0]
			}
			for i, file := range append(files, callFixture(t, export)) {
				_, err := ImportCalls(ctx, st, "111", file)
				require.NoError(t, err)
				if i == 0 {
					continue
				}
				var id int64
				var count int
				require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT min(id),count(*) FROM messages").Scan(&id, &count))
				assert.Equal(t, 1, count)
				_, stored, err := st.GetMessageBodyAndRawContext(ctx, id)
				require.NoError(t, err)
				assert.Equal(t, raw, string(stored))
				var recipient string
				require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT count(*),coalesce(min(pi.identifier_value),'') FROM message_recipients mr JOIN participant_identifiers pi ON pi.participant_id=mr.participant_id WHERE mr.recipient_type='to'`).Scan(&count, &recipient))
				assert.Equal(t, 1, count)
				assert.Equal(t, tc.want, recipient)
			}
		})
	}
}

func TestImportCallsNativeNamesStayInMessage(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	file := callFixture(t, `[`+nativeCall+`,{"id":"334","channel_id":"777","type":0,"author":{"id":"666","username":"Taylor"}}]`)
	summary, err := ImportCalls(ctx, st, "111", file)
	require.NoError(t, err)
	stored, err := st.StoredMessagesContext(ctx, summary.SourceID, discordRawFormat, []string{"333"})
	require.NoError(t, err)
	body, err := st.GetMessageBodyText(ctx, stored["333"].ID)
	require.NoError(t, err)
	assert.Contains(t, body, "Joined: Alex, Sam, 666")
}
