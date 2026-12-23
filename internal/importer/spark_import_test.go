package importer

import (
	"database/sql"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

const sparkScript = `#!/bin/sh
echo "$*" >> "$CALLS"
case "$*" in
 "accounts --json")
 if [ "$MODE" = offline ]; then echo '{"error":{"message":"Desktop unavailable"}}'; exit 1; fi
 if [ "$MODE" = noalias ]; then echo '{"accounts":[{"email":"me@example.test","aliases":null}]}'; exit 0; fi
 echo '{"accounts":[{"email":"me@example.test","aliases":[{"email":"alias@example.test"}],"teams":[{"shared_inboxes":[{"email":"team@example.test"}]}]}]}' ;;
 "search --in me@example.test --order ascending --page 1 --page-size 100 --json")
 echo "$FIRST" ;;
 "search --in me@example.test --order ascending --page 2 --page-size 100 --json")
 if [ "$MODE" = stopped ]; then echo '{"error":{"message":"page unavailable"}}'; exit 1; fi
 echo "$SECOND" ;;
 thread\ *\ --json) echo "$THREAD" ;;
 "attachment 44 --stream")
 if [ "$MODE" = partial ]; then printf broken; exit 1; fi
 printf complete ;;
 *) exit 22 ;;
esac
`

const sparkThread = `{"messages":[
 {"id":1,"type":"email","date":"2025-01-01T00:00:00Z",
 "from":[{"email":"alias@example.test","name":"Owner"}],
 "to":[{"email":"to@example.test"}],"cc":[{"email":"cc@example.test"}],"bcc":[{"email":"bcc@example.test"}],
 "body":"zebraprint","subject":"Example","extra":"retained",
 "attachments":[{"id":44,"size":999,"mime_type":"text/plain","name":"note.txt"}]},
 {"id":2,"date":"2025-01-02T00:00:00Z","type":"shared_email","body":"reply","attachments":null},
 {"id":3,"date":"2025-01-03T00:00:00Z","type":"sharedEmail","body":"another"},
 {"id":4,"type":"draft"},{"id":5,"type":"chat"},{"id":6,"type":"sharedDraft"},
 {"id":7,"type":"email","body":"unlisted"}]}`

const sparkFirst = `{"emails":[{"id":1,"date":"2024-12-31T16:00:00-08:00"},{"id":99,"is_comment":true}],"page":{"has_more":true}}`
const sparkSecond = `{"emails":[{"id":2,"date":"2025-01-02T00:00:00Z"},{"id":3,"date":"2025-01-03T00:00:00Z"}]}`

func sparkFixture(t *testing.T) (*store.Store, string, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell fixture")
	}
	bin := t.TempDir()
	calls := filepath.Join(bin, "calls")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "spark"), []byte(sparkScript), 0700))
	t.Setenv("PATH", bin)
	t.Setenv("CALLS", calls)
	t.Setenv("MODE", "")
	t.Setenv("FIRST", sparkFirst)
	t.Setenv("SECOND", sparkSecond)
	t.Setenv("THREAD", sparkThread)
	return testutil.NewTestStore(t), t.TempDir(), calls
}

func TestSparkMailbox(t *testing.T) {
	st, dir, calls := sparkFixture(t)
	ctx := t.Context()
	t.Setenv("MODE", "stopped")
	summary, err := ImportSpark(ctx, st, "ME@example.test", dir)
	require.ErrorContains(t, err, "page unavailable")
	require.Equal(t, SparkSummary{Saved: 1}, summary)
	rows, total, err := st.ListMessages(0, 10)
	require.NoError(t, err)
	require.Equal(t, int64(1), total)
	id := rows[0].ID
	msg, err := st.GetMessage(id)
	require.NoError(t, err)
	assert.Equal(t, "1@2025-01-01T00:00:00Z", msg.SourceMessageID)
	assert.True(t, msg.IsFromMe)
	assert.Equal(t, "zebraprint", msg.BodyText)
	for _, role := range []string{"to", "cc", "bcc"} {
		recipients, err := st.GetMessageRecipientsContext(ctx, id, role)
		require.NoError(t, err)
		require.Len(t, recipients, 1)
		assert.Equal(t, role+"@example.test", recipients[0].EmailAddress)
	}
	require.Len(t, msg.Attachments, 1)
	file := msg.Attachments[0]
	assert.Equal(t, "note.txt", file.Filename)
	assert.Equal(t, int64(8), file.Size)
	path, err := export.StoragePath(dir, file.ContentHash)
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "complete", string(data))
	raw, err := st.GetMessageRaw(id)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "\n")
	assert.Contains(t, string(raw), "retained")
	assert.NotContains(t, string(raw), "unlisted")
	var format string
	var rfc sql.NullString
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT raw_format, rfc822_message_id FROM message_raw JOIN messages ON messages.id = message_raw.message_id WHERE messages.id = ?"), id).Scan(&format, &rfc))
	assert.Equal(t, "spark_json", format)
	assert.False(t, rfc.Valid)
	_, _, unreadable, err := st.LoopOriginalEvidenceContext(ctx, id)
	require.NoError(t, err)
	assert.False(t, unreadable)
	_, total, err = st.SearchMessages("zebraprint", 0, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(1), total)
	t.Setenv("MODE", "")
	summary, err = ImportSpark(ctx, st, "me@example.test", dir)
	require.NoError(t, err)
	assert.Equal(t, SparkSummary{Saved: 2}, summary)
	rows, total, err = st.ListMessages(0, 10)
	require.NoError(t, err)
	assert.Equal(t, int64(3), total)
	for _, row := range rows {
		assert.Equal(t, msg.ConversationID, row.ConversationID)
	}
	require.NoError(t, os.WriteFile(calls, nil, 0600))
	summary, err = ImportSpark(ctx, st, "me@example.test", dir)
	require.NoError(t, err)
	assert.Empty(t, summary)
	log, err := os.ReadFile(calls)
	require.NoError(t, err)
	assert.NotContains(t, string(log), "thread")
	t.Setenv("FIRST", `{"emails":[{"id":1,"date":"2026-01-01T00:00:00Z"}]}`)
	t.Setenv("THREAD", `{"messages":[{"id":1,"date":"2026-01-01T00:00:00Z","type":"email","body":"replacement"}]}`)
	summary, err = ImportSpark(ctx, st, "me@example.test", dir)
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Saved)
	original, err := st.GetMessageRaw(id)
	require.NoError(t, err)
	assert.Equal(t, raw, original)
}

func TestSparkRetry(t *testing.T) {
	st, dir, _ := sparkFixture(t)
	t.Setenv("MODE", "partial")
	t.Setenv("SECOND", `{"emails":[{"id":2,"date":"2025-01-02T00:00:00Z"},{"id":4,"date":"2025-01-04T00:00:00Z"},{"id":5,"date":"2025-01-05T00:00:00Z"},{"id":6,"date":"2025-01-06T00:00:00Z"}]}`)
	summary, err := ImportSpark(t.Context(), st, "me@example.test", dir)
	require.ErrorContains(t, err, "attachment 44")
	assert.Equal(t, SparkSummary{Saved: 1, Failed: 1}, summary)
	assert.Zero(t, export.LooseBlobWrites(dir))
	t.Setenv("MODE", "")
	summary, err = ImportSpark(t.Context(), st, "me@example.test", dir)
	require.NoError(t, err)
	assert.Equal(t, SparkSummary{Saved: 1}, summary)
}

func TestSparkAccount(t *testing.T) {
	st, dir, _ := sparkFixture(t)
	_, err := ImportSpark(t.Context(), st, "team@example.test", dir)
	require.ErrorContains(t, err, "not found")
	t.Setenv("MODE", "offline")
	_, err = ImportSpark(t.Context(), st, "me@example.test", dir)
	require.ErrorContains(t, err, "Desktop unavailable")
	assert.ErrorContains(t, err, "desktop terminal")
	sources, err := st.ListSources("spark")
	require.NoError(t, err)
	assert.Empty(t, sources)
}

func TestSparkNewAlias(t *testing.T) {
	st, dir, _ := sparkFixture(t)
	t.Setenv("MODE", "noalias")
	t.Setenv("SECOND", "{}")
	_, err := ImportSpark(t.Context(), st, "me@example.test", dir)
	require.NoError(t, err)
	rows, _, err := st.ListMessages(0, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.False(t, rows[0].IsFromMe)
	t.Setenv("MODE", "")
	summary, err := ImportSpark(t.Context(), st, "me@example.test", dir)
	require.NoError(t, err)
	assert.Empty(t, summary)
	msg, err := st.GetMessage(rows[0].ID)
	require.NoError(t, err)
	assert.True(t, msg.IsFromMe)
}
