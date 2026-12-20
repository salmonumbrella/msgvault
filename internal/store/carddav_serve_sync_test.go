package store

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCardDAVServeRemovalFloor(t *testing.T) {
	ctx := t.Context()
	st, id := newPersonFactLedgerStore(t)
	before, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, func(*PersonVCardSnapshot, int64) error { return nil }))
	require.NoError(t, st.DisableCardDAVExport(ctx, id))
	checkpoint, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, func(*PersonVCardSnapshot, int64) error { return nil }))
	require.NoError(t, st.DisableCardDAVExport(ctx, id))
	require.NoError(t, st.withTxContext(ctx, func(tx *loggedTx) error { return pruneCardDAVRemovals(ctx, tx, 0) }))
	current, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		clock, err := readCardDAVClock(ctx, tx, "device")
		if err != nil {
			return err
		}
		for _, invalid := range []string{before, checkpoint, clock.token(clock.head+1, 0)} {
			_, _, err = clock.decode(invalid)
			assert.ErrorIs(t, err, ErrCardDAVSyncToken)
		}
		_, _, err = clock.decode(current)
		require.NoError(t, err)
		_, _, err = clock.decode(clock.token(1, clock.head))
		return err
	}))
}

func TestCardDAVServeRollback(t *testing.T) {
	ctx := t.Context()
	st, id := newPersonFactLedgerStore(t)
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, func(*PersonVCardSnapshot, int64) error { return nil }))
	before, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	stop := errors.New("cancel edit")
	err = st.withTxContext(ctx, func(tx *loggedTx) error {
		if err := st.updateCardDAVProjectionsTx(ctx, tx, `UPDATE persons SET display_name='Temporary' WHERE id=?`, id); err != nil {
			return err
		}
		if err := tx.cardDAVChanges.flush(ctx, tx); err != nil {
			return err
		}
		return stop
	})
	require.ErrorIs(t, err, stop)
	after, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	assert.Equal(t, before, after)
}
