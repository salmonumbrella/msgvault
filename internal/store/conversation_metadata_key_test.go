package store_test

import (
	"database/sql"
	"encoding/json/jsontext"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestUpdateConversationMetadataKey(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	st := testutil.NewTestStore(t)
	ctx := t.Context()

	source, err := st.GetOrCreateSourceContext(ctx, "subreddit", "example")
	require.NoError(err)
	convID, err := st.EnsureConversationWithTypeContext(ctx, source.ID, "r/example", "channel", "r/example")
	require.NoError(err)
	require.NoError(st.SetConversationMetadataContext(ctx, convID, sql.NullString{String: `{"a":1,"b":2}`, Valid: true}))

	// Track physical row rewrites: PostgreSQL ctid changes on every physical
	// UPDATE (even HOT), and a SQLite AFTER UPDATE trigger fires on every
	// modified row.
	if !st.IsPostgreSQL() {
		_, err := st.DB().ExecContext(ctx, `
			CREATE TABLE test_update_counts (n INTEGER NOT NULL);
			INSERT INTO test_update_counts VALUES (0);
			CREATE TRIGGER trg_test_conv_upd AFTER UPDATE ON conversations
			BEGIN UPDATE test_update_counts SET n = n + 1; END;
		`)
		require.NoError(err)
	}
	convVersion := func() string {
		if st.IsPostgreSQL() {
			var ctid string
			require.NoError(st.DB().QueryRowContext(ctx, `SELECT ctid::text FROM conversations WHERE id = $1`, convID).Scan(&ctid))
			return ctid
		}
		var updates int
		require.NoError(st.DB().QueryRowContext(ctx, `SELECT n FROM test_update_counts`).Scan(&updates))
		return strconv.Itoa(updates)
	}

	keep := func(jsontext.Value) (jsontext.Value, error) { return jsontext.Value(`"keep"`), nil }
	require.NoError(st.UpdateConversationMetadataKeyContext(ctx, convID, "subreddit", keep))
	metadata, err := st.GetConversationMetadataContext(ctx, convID)
	require.NoError(err)
	assert.JSONEq(`{"a":1,"b":2,"subreddit":"keep"}`, metadata.String)

	v := convVersion()
	unchanged := func(raw jsontext.Value) (jsontext.Value, error) { return raw, nil }
	require.NoError(st.UpdateConversationMetadataKeyContext(ctx, convID, "subreddit", unchanged))
	assert.Equal(v, convVersion(), "an unchanged metadata key must not rewrite the conversation row")
}
