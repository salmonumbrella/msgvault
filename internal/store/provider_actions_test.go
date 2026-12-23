package store_test

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
	"testing"
)

func TestProviderActionsLifecycle(t *testing.T) {
	st, source, id := tagFixture(t, "gmail", "receipt-message")
	ctx := t.Context()
	request := store.ProviderAction{Receipt: emailtags.Receipt{ActionKey: "key", Kind: emailtags.KindEmailTags}, SourceID: source.ID, Owner: "owner", MessageID: id, RequestJSON: `{"add":["Next"]}`}
	row, run, err := st.BeginProviderActionContext(ctx, request)
	require.NoError(t, err)
	require.True(t, run)
	assert.Equal(t, emailtags.StatusUnknown, row.Status)
	assert.Equal(t, 1, row.Attempts)
	assert.False(t, row.CreatedAt.IsZero())
	assert.False(t, row.UpdatedAt.IsZero())
	again, run, err := st.BeginProviderActionContext(ctx, request)
	require.NoError(t, err)
	assert.False(t, run)
	assert.Equal(t, row, again)
	conflict := request
	conflict.RequestJSON = `{}`
	_, _, err = st.BeginProviderActionContext(ctx, conflict)
	require.ErrorIs(t, err, store.ErrProviderActionConflict)
	stale := row
	stale.Attempts++
	_, err = st.FinishProviderActionContext(ctx, stale, emailtags.StatusApplied, "", `{}`)
	require.Error(t, err)
	row, err = st.FinishProviderActionContext(ctx, row, emailtags.StatusFailed, "provider_write_failed", "")
	require.NoError(t, err)
	row, run, err = st.BeginProviderActionContext(ctx, request)
	require.NoError(t, err)
	assert.True(t, run)
	assert.Equal(t, 2, row.Attempts)
	row, err = st.FinishProviderActionContext(ctx, row, emailtags.StatusApplied, "", `{"tags":["Next"]}`)
	require.NoError(t, err)
	_, err = st.FinishProviderActionContext(ctx, row, emailtags.StatusFailed, "", "")
	require.Error(t, err)
	again, run, err = st.BeginProviderActionContext(ctx, request)
	require.NoError(t, err)
	assert.False(t, run)
	assert.Equal(t, row, again)
	for _, status := range []string{"pending", "failed"} {
		other := request
		other.ActionKey = status
		_, _, err := st.BeginProviderActionContext(ctx, other)
		require.NoError(t, err)
		_, err = st.DB().ExecContext(ctx, st.Rebind(`UPDATE provider_actions SET status=? WHERE source_id=? AND action_key=?`), status, source.ID, status)
		require.NoError(t, err)
		claimed, run, err := st.BeginProviderActionContext(ctx, other)
		require.NoError(t, err)
		assert.True(t, run)
		assert.Equal(t, 2, claimed.Attempts)
	}
	other := request
	other.Owner = "grant:synthetic"
	_, run, err = st.BeginProviderActionContext(ctx, other)
	require.NoError(t, err)
	assert.True(t, run)
	source2, err := st.GetOrCreateSource("gmail", "second@example.test")
	require.NoError(t, err)
	other.SourceID = source2.ID
	_, run, err = st.BeginProviderActionContext(ctx, other)
	require.NoError(t, err)
	assert.True(t, run)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`DELETE FROM sources WHERE id=?`), source2.ID)
	require.NoError(t, err)
	var count int
	require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`SELECT COUNT(*) FROM provider_actions WHERE source_id=?`), source2.ID).Scan(&count))
	assert.Zero(t, count)
}

func TestProviderActionsUpgrade(t *testing.T) {
	st, source, id := tagFixture(t, "gmail", "upgrade-message")
	_, err := st.DB().ExecContext(t.Context(), `DROP TABLE provider_actions`)
	require.NoError(t, err)
	_, err = st.DB().ExecContext(t.Context(), `UPDATE archive_metadata SET value='72' WHERE key='schema_version'`)
	require.NoError(t, err)
	require.NoError(t, st.InitSchemaContext(t.Context()))
	row, run, err := st.BeginProviderActionContext(t.Context(), store.ProviderAction{Receipt: emailtags.Receipt{ActionKey: "upgrade", Kind: emailtags.KindEmailTags}, SourceID: source.ID, Owner: "owner", MessageID: id, RequestJSON: "{}"})
	require.NoError(t, err)
	assert.True(t, run)
	assert.Equal(t, "unknown", row.Status)
}
