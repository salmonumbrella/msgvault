package query

import (
	"context"
	"database/sql"
	"testing"

	"go.kenn.io/msgvault/internal/sqliteutil"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseMarkedBodyContextHonorsCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	plain, _, _, err := parseMarkedBodyContext(ctx, "body", bodyContextMarkers{})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, plain)
}

func TestValidBodyContextPrefixIsRuneSafe(t *testing.T) {
	t.Parallel()
	prefix, truncated, err := validBodyContextPrefix([]byte("abcéz"), 4)
	require.NoError(t, err)
	assert.Equal(t, "abc", prefix)
	assert.True(t, truncated)
}

func TestScanBodyContextsOrdersMatches(t *testing.T) {
	t.Parallel()
	if !sqliteutil.Available {
		t.Skip("SQLite driver unavailable")
	}
	db, err := sql.Open(sqliteutil.DriverName(), ":memory:")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })
	rows, err := db.QueryContext(t.Context(), "VALUES (2,0,'[b]'), (1,1,'[a]'), (1,0,'[a]')")
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	parsed, err := NewSQLiteEngine(db).scanBodyContexts(t.Context(), rows,
		map[int64]string{1: "a", 2: "b"}, bodyContextMarkers{start: "[", end: "]"})
	require.NoError(t, err)
	assert.Equal(t, []parsedBodyContext{
		{messageID: 1, group: 0, plain: "a", spans: []bodyContextSpan{{0, 1}}},
		{messageID: 1, group: 1, plain: "a", spans: []bodyContextSpan{{0, 1}}},
		{messageID: 2, group: 0, plain: "b", spans: []bodyContextSpan{{0, 1}}},
	}, parsed)
}
