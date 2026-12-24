package query

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"go.kenn.io/msgvault/internal/sqliteutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMarkedBodyContextHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, _, _, err := parseMarkedBodyContext(ctx, "body", bodyContextMarkers{})
	require.ErrorIs(t, err, context.Canceled)
}

func TestBodyContextGuardRejectsArtificialTokenBoundary(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", messageBodyContextChunkCoreBytes+100)
	chunks := makeBodyContextChunks(1, body, 1)
	require.GreaterOrEqual(t, len(chunks), 2)

	second := chunks[1]
	state := bodyContextSourceState{}
	assert.False(t, bodyContextSpanIsSafe(second, bodyContextSpan{
		start: 0,
		end:   10,
	}, state), "a token cut at the left guard cannot become a context match")
	assert.True(t, bodyContextSpanIsSafe(second, bodyContextSpan{
		start: second.coreStart - second.start,
		end:   second.coreStart - second.start + 10,
	}, state), "an interior match owned by the core is safe")
}

func TestValidBodyContextPrefixIsRuneSafe(t *testing.T) {
	t.Parallel()
	prefix, truncated, err := validBodyContextPrefix([]byte("abcéz"), 4)
	require.NoError(t, err)
	assert.Equal(t, "abc", prefix)
	assert.True(t, truncated)
}

func TestScanRawBodyContextsOrdersMatches(t *testing.T) {
	t.Parallel()
	if !sqliteutil.Available {
		t.Skip("SQLite driver unavailable")
	}
	db, err := sql.Open(sqliteutil.DriverName(), ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	rows, err := db.QueryContext(t.Context(), "VALUES (2,0,1,'d'), (1,1,1,'c'), (1,0,2,'b'), (1,0,1,'a')")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	raw, err := scanRawBodyContexts(rows)
	require.NoError(t, err)
	assert.Equal(t, []rawBodyContext{{1, 0, 1, "a"}, {1, 0, 2, "b"}, {1, 1, 1, "c"}, {2, 0, 1, "d"}}, raw)
}
