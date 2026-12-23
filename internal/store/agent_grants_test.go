package store_test

import (
	"crypto/sha256"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestAgentGrantStorage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	const permissions = `["verification.read","search.read","message.read","message.archive","attachment.read","stats.read","draft.create","draft.edit","draft.delete","calendar.read","calendar.event.read","calendar.write","calendar.invite"]`
	_, err := st.DB().ExecContext(ctx, `INSERT INTO agent_grants (id,label,secret_sha256,permissions,sources,created_at)
 VALUES ('fixed','reader','0000000000000000000000000000000000000000000000000000000000000000','`+permissions+`',
 '[{"id":1,"type":"imap","identifier":"reader@example.test","sender_keys":["me@example.test"],"incoming_senders":["codes@example.test"]}]',CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
	rows, err := st.ListAgentGrants(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	for _, name := range strings.Split(strings.Trim(permissions, `[]"`), `","`) {
		p, known := agentgrant.KnownPermission(name)
		require.True(t, known, name)
		assert.True(t, rows[0].HasPermission(p), name)
	}
	src := agentgrant.SourceRef{ID: 1, Type: "imap", Identifier: "reader@example.test", SenderKeys: []string{"me@example.test"}, IncomingSenderKeys: []string{"codes@example.test"}}
	assert.Equal(t, []agentgrant.SourceRef{src}, rows[0].Sources)
	_, err = st.DB().ExecContext(ctx, `UPDATE agent_grants SET sources='[{"renamed_senders":["codes@example.test"]}]'`)
	require.NoError(t, err)
	healthy := rows[0]
	healthy.ID = "healthy"
	require.NoError(t, st.SaveAgentGrant(ctx, healthy))
	loaded := agentgrant.NewRegistry()
	require.ErrorContains(t, loaded.Load(ctx, st), "fixed")
	assert.Equal(t, []agentgrant.Grant{healthy.Grant}, loaded.List())
	require.NoError(t, st.DeleteAgentGrant(ctx, healthy.ID))

	_, err = st.DB().ExecContext(ctx, `UPDATE agent_grants SET sources='[]', permissions='["message.read","future.read"]'`)
	require.NoError(t, err)
	rows, err = st.ListAgentGrants(ctx)
	require.ErrorContains(t, err, "fixed")
	assert.Empty(t, rows)
	require.NoError(t, st.DeleteAgentGrant(ctx, "fixed"))

	reg := agentgrant.NewRegistry()
	require.NoError(t, reg.Load(ctx, st))
	_, secret, g, err := reg.IssuePersisted(ctx, "reader", []agentgrant.Permission{agentgrant.PermissionMessageRead}, []agentgrant.SourceRef{src}, time.Now().UTC().Add(time.Hour).Truncate(time.Second))
	require.NoError(t, err)
	rows, err = st.ListAgentGrants(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, sha256.Sum256([]byte(secret)), rows[0].Digest)
	assert.WithinDuration(t, g.CreatedAt, rows[0].CreatedAt, time.Microsecond)
	g.CreatedAt = rows[0].CreatedAt
	assert.Equal(t, g, rows[0].Grant)
	raw, err := st.DB().QueryContext(ctx, "SELECT * FROM agent_grants")
	require.NoError(t, err)
	defer raw.Close()
	require.True(t, raw.Next())
	var fields [7]string
	require.NoError(t, raw.Scan(&fields[0], &fields[1], &fields[2], &fields[3], &fields[4], &fields[5], &fields[6]))
	assert.NotContains(t, strings.Join(fields[:], ""), secret)
	require.NoError(t, raw.Err())
}
