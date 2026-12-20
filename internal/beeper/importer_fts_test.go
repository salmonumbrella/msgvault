//go:build fts5

package beeper

import (
	"testing"

	"github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

// TestImportIndexesFTS verifies imported messages (including voice-note
// transcriptions) land in the SQLite FTS5 index. Gated on the fts5 build tag
// and skipped on PostgreSQL, which uses a tsvector column instead of the
// messages_fts vtable (fbmessenger FTS test pattern).
func TestImportIndexesFTS(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	testutil.SkipIfPostgres(t, "directly MATCH-queries the SQLite FTS5 vtable")

	f := newFakeBeeper(t)
	f.addChat(e2eChat())
	imp, st, done := newTestImporter(t, f)
	defer done()

	_, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal"})
	require.NoError(err)
	require.True(st.FTS5Available(), "fts5 build tag set but FTS5 unavailable")

	var ftsHits int
	require.NoError(st.DB().QueryRowContext(
		t.Context(),
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH 'tomorrow'`).Scan(&ftsHits))
	assert.Equal(1, ftsHits, "voice transcription must be FTS-indexed")

	require.NoError(st.DB().QueryRowContext(
		t.Context(),
		`SELECT COUNT(*) FROM messages_fts`).Scan(&ftsHits))
	assert.Equal(43, ftsHits, "every persisted message must be FTS-indexed")
}

func TestBeeperContextFTSFailure(t *testing.T) {
	testutil.SkipIfPostgres(t, "SQLite authorizer fails only the FTS insert")
	x := newContextFixture(t)
	s := x.imp.store
	deny := true
	refresh := sqliteAuthorizerRefresher(t, s, func(action int, table, _, _ string) int {
		if deny && action == sqlite3.SQLITE_INSERT && table == "messages_fts" {
			return sqlite3.SQLITE_DENY
		}
		return sqlite3.SQLITE_OK
	})
	refresh()
	x.chat.Msgs[1].Text = "unindexed edit"
	_, err := x.refresh(t.Context())
	require.ErrorIs(t, err, errContextPartial)
	deny = false
	refresh()
	body, _, err := s.GetMessageBodyAndRawContext(t.Context(), x.id)
	require.NoError(t, err)
	assert.Equal(t, "unindexed edit", body)
	x.chat.Msgs[1].Text = "msg 1"
	_, err = x.refresh(t.Context())
	require.NoError(t, err)
	var indexed string
	require.NoError(t, s.DB().QueryRowContext(t.Context(), `SELECT body FROM messages_fts WHERE rowid=?`, x.id).Scan(&indexed))
	assert.Equal(t, "msg 1", indexed)
}
