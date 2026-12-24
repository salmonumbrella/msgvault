package imazingcsv

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportReactions(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	dir := t.TempDir()
	importer := NewImporter(st, Options{Owner: "+15550000001", Timezone: "America/New_York"})
	const outgoing = "Ann Lee,2024-01-15 19:00:00,,,SMS,Outgoing,,,,,,hello,,"
	const incoming = "Ann Lee,2024-01-15 19:01:00,,,SMS,Incoming,+15550000002,Ann Lee,,,,reply,,"
	const heart = "Ann Lee reacted with ❤️ on 1/15/2024 7:06:00 PM"
	full := func(cell string) string {
		return testHeader + ",Reactions\n" + outgoing + ",\"" + cell + "\"\n" + incoming + ",\n"
	}
	run := func(csv string, count int) []store.ReactionRef {
		t.Helper()
		writeTestFile(t, filepath.Join(dir, "chat.csv"), csv)
		summary, err := importer.ImportPath(ctx, dir)
		require.NoError(t, err)
		assert.Equal(t, count, summary.Reactions)
		id := messageIDByBody(t, st, "hello")
		saved, err := st.MessageReactionsBatchContext(ctx, []int64{id})
		require.NoError(t, err)
		return saved[id]
	}

	got := run(full(heart), 1)
	require.Len(t, got, 1)
	var ann int64
	require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT id FROM participants WHERE phone_number = '+15550000002'`).Scan(&ann))
	assert.Equal(t, ann, got[0].ParticipantID)
	assert.Equal(t, "emoji", got[0].Type)
	assert.Equal(t, "❤️", got[0].Value)
	assert.True(t, got[0].CreatedAt.Equal(time.Date(2024, 1, 16, 0, 6, 0, 0, time.UTC)))

	// Without Ann's incoming message, the same reaction has only a name to match.
	assert.Equal(t, got, run(testHeader+",Reactions\n"+outgoing+","+heart+"\n", 1))

	// A later export adds Bob's heart in the same second as Ann's.
	both := full(heart + "\nBob reacted with ❤️ on 1/15/2024 7:06:00 PM")
	hearts := run(both, 2)
	require.Len(t, hearts, 2)
	assert.Contains(t, hearts, got[0])
	assert.NotEqual(t, hearts[0].ParticipantID, hearts[1].ParticipantID)
	assert.ElementsMatch(t, hearts, run(both, 2))

	updated := run(full("guest@example.test reacted with 👍 on 1/15/2024 7:07:00 PM"), 1)
	require.Len(t, updated, 3)
	assert.Subset(t, updated, hearts)
	assert.Contains(t, []string{updated[0].Value, updated[1].Value, updated[2].Value}, "👍")

	t.Run("retry restores reactor observation", func(t *testing.T) {
		source, err := st.GetSourceByTypeAndIdentifier(ctx, SourceType, "+15550000001")
		require.NoError(t, err)
		var guest int64
		require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT id FROM participants WHERE email_address = 'guest@example.test'`).Scan(&guest))

		// Simulate an import interrupted after saving the reaction.
		_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM participant_contact_observations WHERE participant_id = ?"), guest)
		require.NoError(t, err)
		_, err = importer.ImportPath(ctx, dir)
		require.NoError(t, err)
		restored, err := st.ListParticipantObservationsContext(ctx, guest, true)
		require.NoError(t, err)
		require.Len(t, restored, 1)
		require.NotNil(t, restored[0].SourceID)
		assert.Equal(t, source.ID, *restored[0].SourceID)
	})
}

func TestParseReactions(t *testing.T) {
	at := time.Date(2024, 1, 15, 19, 6, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, cell string
		want       []reaction
		skipped    int
	}{
		{"multiple", "You reacted with 👩🏽‍💻 on 1/15/2024 7:06:00 PM\r\n+15550000002 reacted with a sticker on 1/15/2024 7:06:00 PM\nAnn on call reacted with ❤️ on 1/15/2024 7:06:00 PM",
			[]reaction{{"You", "emoji", "👩🏽‍💻", at}, {"+15550000002", "sticker", "sticker", at}, {"Ann on call", "emoji", "❤️", at}}, 0},
		{"removal phrase in name", "Ann removed the reaction team reacted with ❤️ on 1/15/2024 7:06:00 PM",
			[]reaction{{"Ann removed the reaction team", "emoji", "❤️", at}}, 0},
		{"reaction phrase in name", "Ann reacted with joy reacted with ❤️ on 1/15/2024 7:06:00 PM",
			[]reaction{{"Ann reacted with joy", "emoji", "❤️", at}}, 0},
		{"removed", "Ann removed the reaction ❤️ on 1/15/2024 7:06:00 PM", nil, 1},
		{"joined", "Ann reacted with ❤️ on 1/15/2024 7:06:00 PM Bob reacted with 👍 on 1/15/2024 7:07:00 PM", nil, 1},
		{"count both unknown line and bad time", "unknown\nAnn reacted with 👍 on yesterday", nil, 2},
		{"blank", " \n", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, skipped := parseReactions(tc.cell, time.UTC)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.skipped, skipped)
		})
	}
}

func TestReactionIdentities(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	dir := t.TempDir()
	// The phone reaction must use the number even when an email sender displays it as a name.
	writeTestFile(t, filepath.Join(dir, "chat.csv"), testHeader+",Reactions\n"+`Friends,2024-01-15 19:00:00,,,iMessage,Incoming,+15550000002,Sam,,,,hello,,,"You reacted with ❤️ on 1/15/2024 7:06:00 PM
+1 (555) 000-0004 reacted with 👍 on 1/15/2024 7:06:01 PM
Guest 1234567890 reacted with 👋 on 1/15/2024 7:06:02 PM
Sam reacted with a sticker on 1/15/2024 7:06:03 PM"
Friends,2024-01-15 19:01:00,,,iMessage,Incoming,+15550000003,Sam,,,,reply,,,
Friends,2024-01-15 19:02:00,,,iMessage,Incoming,alex@example.test,+1 (555) 000-0004,,,,another reply,,,
`)
	_, err := NewImporter(st, Options{Owner: "+15550000001", Timezone: "UTC"}).ImportPath(ctx, dir)
	require.NoError(t, err)
	rows, err := st.DB().QueryContext(ctx, `SELECT r.reaction_value, COALESCE(p.phone_number, p.display_name)
	FROM reactions r JOIN participants p ON p.id = r.participant_id`)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	got := map[string]string{}
	for rows.Next() {
		var value, who string
		require.NoError(t, rows.Scan(&value, &who))
		got[value] = who
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, map[string]string{"❤️": "+15550000001", "👍": "+15550000004", "👋": "Guest 1234567890", "sticker": "Sam"}, got)
}
