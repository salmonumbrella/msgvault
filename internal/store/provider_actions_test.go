package store_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestProviderActionUpgradeAndClaims(t *testing.T) {
	s := testutil.NewTestStore(t)
	ctx := t.Context()
	_, err := s.DB().ExecContext(ctx, "DROP TABLE provider_actions")
	require.NoError(t, err)
	_, err = s.DB().ExecContext(ctx, "UPDATE archive_metadata SET value='71' WHERE key='schema_version'")
	require.NoError(t, err)
	require.NoError(t, s.InitSchemaUnlessCurrentContext(ctx))
	action := emailtags.Action{Key: "step", Kind: "tags", MessageID: 12, SourceID: 8, Provider: "imap", ProviderMessageID: "Inbox|5", Account: "a@example.test", Mailbox: "Inbox", UIDValidity: 1, UID: 5, Add: []string{"A", "B"}}
	first, write, err := s.BeginProviderActionContext(ctx, "owner", action)
	require.NoError(t, err)
	require.True(t, write)
	assert.Equal(t, 1, first.Receipt.Attempts)
	old := *first
	require.NoError(t, s.FinishProviderActionContext(ctx, first, emailtags.Failed, "provider_write_failed", ""))
	action.Add = []string{"b", "a"}
	next, write, err := s.BeginProviderActionContext(ctx, "owner", action)
	require.NoError(t, err)
	require.True(t, write)
	assert.Equal(t, 2, next.Receipt.Attempts)
	require.Error(t, s.FinishProviderActionContext(ctx, &old, emailtags.Applied, "", "{}"))
	action.UIDValidity++
	_, _, err = s.BeginProviderActionContext(ctx, "owner", action)
	require.ErrorContains(t, err, "action_conflict")
	list, err := s.ListProviderActionsContext(ctx, emailtags.ActionQuery{MessageID: 12, Limit: 5}, "", action)
	require.NoError(t, err)
	require.Len(t, list.Actions, 1)
	assert.Equal(t, emailtags.Unknown, list.Actions[0].Status)
}

func TestProviderActionInterruptedClaim(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "fixture.db")
	s := testutil.NewSQLiteTestStoreAt(t, path)
	action := emailtags.Action{Key: "one", Provider: "gmail", SourceID: 8, Account: "a@example.test", ProviderMessageID: "gmail-7", MessageID: 7, Kind: "tags", Add: []string{"Label_a"}}
	_, write, err := s.BeginProviderActionContext(ctx, "owner", action)
	require.NoError(t, err)
	require.True(t, write)
	require.NoError(t, s.Close())
	reopened, err := store.OpenForTest(ctx, path)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, reopened.Close()) })
	claim, write, err := reopened.BeginProviderActionContext(ctx, "owner", action)
	require.NoError(t, err)
	assert.False(t, write)
	assert.Equal(t, emailtags.Unknown, claim.Receipt.Status)
	assert.Equal(t, 1, claim.Receipt.Attempts)
}

func TestProviderActionConcurrentClaim(t *testing.T) {
	s := testutil.NewTestStore(t)
	archived := true
	action := emailtags.Action{Key: "same", MessageID: 1, SourceID: 8, Provider: "gmail", Account: "a@example.test", ProviderMessageID: "gmail-1", Kind: "archive", Archived: &archived}
	type result struct {
		claim *store.ProviderAction
		write bool
		err   error
	}
	done := make(chan result, 2)
	for range 2 {
		go func() {
			claim, write, err := s.BeginProviderActionContext(t.Context(), "owner", action)
			done <- result{claim, write, err}
		}()
	}
	first, second := <-done, <-done
	require.NoError(t, first.err)
	require.NoError(t, second.err)
	require.NotEqual(t, first.write, second.write)
	if second.write {
		first, second = second, first
	}
	require.NotNil(t, first.claim)
	require.NotNil(t, second.claim)
	assert.Equal(t, first.claim.Receipt, second.claim.Receipt)
	assert.Equal(t, emailtags.Unknown, second.claim.Receipt.Status)
	assert.Equal(t, 1, second.claim.Receipt.Attempts)
}
