package store

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPaymentHistoryCountsAsUserOwnedState(t *testing.T) {
	require := require.New(t)
	ctx := t.Context()
	st, err := OpenForTest(ctx, filepath.Join(t.TempDir(), "payments.db"))
	require.NoError(err)
	t.Cleanup(func() { require.NoError(st.Close()) })
	require.NoError(st.InitSchema())
	var id, revision int64
	require.NoError(st.db.QueryRowContext(ctx, `INSERT INTO persons (vcard_uid) VALUES ('synthetic-payee-uid')
		RETURNING id, revision`).Scan(&id, &revision))
	owned := func() bool {
		var got bool
		require.NoError(st.withTxContext(ctx, func(tx *loggedTx) error {
			var err error
			got, err = st.personHasUserOwnedStateTx(ctx, tx, id, revision)
			return err
		}))
		return got
	}
	require.False(owned(), "a bare person holds no user-owned state")
	_, err = st.db.ExecContext(ctx, `INSERT INTO person_payment_versions
		(person_uid, instructions, sender, sent_at, valid_from)
		VALUES ('synthetic-payee-uid', '{}', 'sender@example.test', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	require.NoError(err)
	assert.True(t, owned(), "payment history keeps a CardDAV delete from dropping the person")
}
