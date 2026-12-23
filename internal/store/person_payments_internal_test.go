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
	owned := func(id, revision int64) bool {
		var got bool
		require.NoError(st.withTxContext(ctx, func(tx *loggedTx) error {
			var err error
			got, err = st.personHasUserOwnedStateTx(ctx, tx, id, revision)
			return err
		}))
		return got
	}
	addPayment := func(uid string) {
		_, err := st.db.ExecContext(ctx, `INSERT INTO person_payment_versions
			(person_uid, instructions, sender, sent_at, valid_from)
			VALUES (?, '{}', 'sender@example.test', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, uid)
		require.NoError(err)
	}
	require.False(owned(id, revision), "a bare person holds no user-owned state")
	addPayment("synthetic-payee-uid")
	assert.True(t, owned(id, revision), "payment history keeps a CardDAV delete from dropping the person")

	// A merge survivor whose only payment sits under the absorbed person's UID.
	var survivorID, survivorRevision int64
	require.NoError(st.db.QueryRowContext(ctx, `INSERT INTO persons (vcard_uid) VALUES ('synthetic-survivor-uid')
		RETURNING id, revision`).Scan(&survivorID, &survivorRevision))
	_, err = st.db.ExecContext(ctx, `INSERT INTO person_uid_aliases (retired_uid, surviving_person_id, reason)
		VALUES ('synthetic-absorbed-uid', ?, 'merge')`, survivorID)
	require.NoError(err)
	require.False(owned(survivorID, survivorRevision), "a merge alias alone holds no user-owned state")
	addPayment("synthetic-absorbed-uid")
	assert.True(t, owned(survivorID, survivorRevision), "a payment under a merged-in UID counts for the survivor")
}

func TestStoredPaymentWithUnknownMemberFailsClosed(t *testing.T) {
	require := require.New(t)
	ctx := t.Context()
	st, err := OpenForTest(ctx, filepath.Join(t.TempDir(), "payments.db"))
	require.NoError(err)
	t.Cleanup(func() { require.NoError(st.Close()) })
	require.NoError(st.InitSchema())
	var id int64
	require.NoError(st.db.QueryRowContext(ctx, `INSERT INTO persons (vcard_uid) VALUES ('synthetic-payee-uid')
		RETURNING id`).Scan(&id))
	_, err = st.db.ExecContext(ctx, `INSERT INTO person_payment_versions
		(person_uid, instructions, sender, sent_at, valid_from)
		VALUES ('synthetic-payee-uid', '{"method":"other","note":"SYNTH-ACCT-A","extra_member":"XX00-SYNTH"}',
			'sender@example.test', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	require.NoError(err)

	versions, err := st.ListPersonPaymentsContext(ctx, id)
	require.ErrorIs(err, errStoredPaymentDecode)
	assert.Nil(t, versions)
	for _, stored := range []string{"SYNTH-ACCT-A", "XX00-SYNTH", "extra_member", "sender@example.test"} {
		assert.NotContains(t, err.Error(), stored)
	}
	var receipts int
	require.NoError(st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM person_payment_reads`).Scan(&receipts))
	assert.Zero(t, receipts, "a failed read writes no receipt")
}
