package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reviewLocalCard(snap *PersonVCardSnapshot, _ int64) (string, error) {
	return cardDAVBodyHash(snap)
}

func TestCardDAVServeRemovalFloor(t *testing.T) {
	ctx := t.Context()
	st, id := newPersonFactLedgerStore(t)
	before, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, reviewLocalCard))
	require.NoError(t, st.DisableCardDAVExport(ctx, id))
	checkpoint, err := st.CardDAVSyncToken(ctx, "device")
	require.NoError(t, err)
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, reviewLocalCard))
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
	require.NoError(t, st.ReviewCardDAVExport(ctx, id, true, reviewLocalCard))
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

func TestCardDAVServeMembershipPlans(t *testing.T) {
	st := openTestStore(t)
	for _, tc := range []struct {
		name, query string
		args        []any
	}{
		{"edit", fmt.Sprintf(cardDAVCandidatesQuery, "(?)"), []any{"changed"}},
		{"page", cardDAVChangesQuery, []any{1, 0, 256}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := st.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+tc.query, tc.args...)
			require.NoError(t, err)
			defer func() { _ = rows.Close() }()
			var steps []string
			for rows.Next() {
				var id, parent, unused int
				var detail string
				require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
				steps = append(steps, detail)
			}
			require.NoError(t, rows.Err())
			plan := strings.Join(steps, "\n")
			for _, table := range []string{"p", "e", "i", "c"} {
				assert.Contains(t, plan, "SEARCH "+table+" ")
			}
			assert.Contains(t, plan, "vcard_uid=?")
		})
	}
}
