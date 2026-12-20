package store_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestBeeperSendUpgrade(t *testing.T) {
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	for _, id := range []string{"fresh", "upgrade"} {
		if id == "upgrade" {
			_, err := st.DB().ExecContext(ctx, "DROP TABLE beeper_sends")
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, "UPDATE archive_metadata SET value = '71' WHERE key = 'schema_version'")
			require.NoError(t, err)
			require.NoError(t, st.InitSchemaUnlessCurrentContext(ctx))
		}
		op := store.BeeperSend{OperationID: id, RequestHash: "request", PayloadHash: "payload"}
		require.NoError(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", "claim"))
		op.OperationID += "2"
		require.ErrorIs(t, st.RecordBeeperSendContext(ctx, op, "remote_unknown", "claim"), store.ErrBeeperSendConflict)
	}
}

func TestBeeperSendInterruptedClaimSurvivesRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "archive.db")
	st := testutil.NewSQLiteTestStoreAt(t, path)
	op := store.BeeperSend{OperationID: "lost", RequestHash: "req", PayloadHash: "payload"}
	require.NoError(t, st.RecordBeeperSendContext(t.Context(), op, "remote_unknown", "claim"))
	require.NoError(t, st.Close())
	reopened, err := store.OpenForTest(t.Context(), path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	got, err := reopened.BeeperSendOutcomeContext(t.Context(), op)
	require.NoError(t, err)
	require.Equal(t, "claim", got)
	op.OperationID = "other"
	require.ErrorIs(t, reopened.RecordBeeperSendContext(t.Context(), op, "remote_unknown", "claim"), store.ErrBeeperSendConflict)
}
