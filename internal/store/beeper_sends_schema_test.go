package store_test

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperSendUpgrade(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	src, err := st.GetOrCreateSource("beeper", "work")
	require.NoError(t, err)
	for _, id := range []string{"fresh", "upgrade"} {
		if id == "upgrade" {
			_, err = st.DB().ExecContext(ctx, "DROP TABLE beeper_sends")
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, "UPDATE archive_metadata SET value = '72' WHERE key = 'schema_version'")
			require.NoError(t, err)
			require.NoError(t, st.InitSchemaUnlessCurrentContext(ctx))
		}
		const claim = `INSERT INTO beeper_sends
			(source_id, account_id, operation_id, request_hash, payload_hash, status, outcome)
			VALUES (?, 'work', ?, 'request', 'payload', 'remote_unknown', '{"status":"remote_unknown"}')
			ON CONFLICT DO NOTHING`
		for i, key := range []string{id, id + "2"} {
			result, err := st.DB().ExecContext(ctx, st.Rebind(claim), src.ID, key)
			require.NoError(t, err)
			n, err := result.RowsAffected()
			require.NoError(t, err)
			require.EqualValues(t, 1-i, n)
		}
		const index = "idx_beeper_sends_archived_message_id"
		if st.IsPostgreSQL() {
			assertPostgresIndexDefinitionContains(t, st.DB(), index, "(archived_message_id)")
		} else {
			assertSQLiteIndexDefinitionContains(t, st.DB(), index, "(archived_message_id)")
		}
	}
}
