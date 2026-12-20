package cmd

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/emailtags"
	"go.kenn.io/msgvault/internal/testutil"
)

func assertTagReplay(t *testing.T, first, replay *emailtags.MessageTagResult) {
	t.Helper()
	require.NotEmpty(t, first.AvailableTags)
	assert.False(t, first.AvailableTagsOmitted)
	want := *first
	want.AvailableTags = []emailtags.MessageTag{}
	want.AvailableTagsOmitted = true
	assert.Equal(t, &want, replay)
}

func TestProviderActionRecovery(t *testing.T) {
	ctx := t.Context()
	st, source, id, _, _, client, provider := newArchiveDaemon(t)
	archived := true
	step := emailtags.ArchiveChange{ActionKey: "archive", Archived: &archived, DryRun: true}
	_, err := client.ArchiveMessage(ctx, id, step)
	require.NoError(t, err)
	query := emailtags.ActionQuery{MessageID: id, Limit: 10}
	list, err := client.ListProviderActions(ctx, query)
	require.NoError(t, err)
	require.Empty(t, list.Actions)
	step.DryRun = false
	provider.failReadback.Store(true)
	_, err = client.ArchiveMessage(ctx, id, step)
	var failure *emailtags.MessageTagError
	require.ErrorAs(t, err, &failure)
	require.NotNil(t, failure.Receipt)
	assert.Equal(t, emailtags.Unknown, failure.Receipt.Status)
	stored, err := st.ListProviderActionsContext(ctx, query, "", failure.Receipt.Action)
	require.NoError(t, err)
	require.Len(t, stored.Actions, 1)
	assert.Equal(t, emailtags.Unknown, stored.Actions[0].Status)
	assert.EqualValues(t, 1, provider.writes.Load())
	reads := provider.reads.Load()
	_, err = client.ArchiveMessage(ctx, id, step)
	assert.Equal(t, reads+1, provider.reads.Load())
	require.ErrorAs(t, err, &failure)
	require.NotNil(t, failure.Receipt)
	assert.Equal(t, emailtags.Unknown, failure.Receipt.Status)
	assert.Equal(t, 1, failure.Receipt.Attempts)
	assert.EqualValues(t, 1, provider.writes.Load())
	provider.failReadback.Store(false)
	provider.reject.Store(true)
	tags := &emailtags.MessageTagChange{ActionKey: "label", Remove: []string{"Label_keep"}}
	_, err = client.MessageTags(ctx, id, tags, "")
	require.ErrorAs(t, err, &failure)
	require.NotNil(t, failure.Receipt)
	assert.Equal(t, emailtags.Failed, failure.Receipt.Status)
	list, err = client.ListProviderActions(ctx, emailtags.ActionQuery{Failed: true, Limit: 10})
	require.NoError(t, err)
	require.Len(t, list.Actions, 1)
	assert.Equal(t, "label", list.Actions[0].Key)
	assert.Equal(t, source.ID, list.Actions[0].SourceID)
	provider.reject.Store(false)
	assert.EqualValues(t, 2, provider.writes.Load())
	reads = provider.reads.Load()
	result, err := client.ArchiveMessage(ctx, id, step)
	assert.Equal(t, reads+1, provider.reads.Load())
	require.NoError(t, err)
	require.NotNil(t, result.Receipt)
	assert.Equal(t, emailtags.Applied, result.Receipt.Status)
	assert.EqualValues(t, 2, provider.writes.Load())
	updated, err := client.MessageTags(ctx, id, tags, "")
	require.NoError(t, err)
	require.NotNil(t, updated.Receipt)
	assert.Equal(t, 2, updated.Receipt.Attempts)
	assert.EqualValues(t, 3, provider.writes.Load())
	connections := provider.connects.Load()
	replay, err := client.MessageTags(ctx, id, tags, "")
	require.NoError(t, err)
	assertTagReplay(t, updated, replay)
	assert.Equal(t, connections, provider.connects.Load())
	restore := false
	step.Archived = &restore
	_, err = client.ArchiveMessage(ctx, id, step)
	require.ErrorContains(t, err, "action_conflict")
	assert.Equal(t, connections, provider.connects.Load())
	step.ActionKey = "restore"
	_, err = client.ArchiveMessage(ctx, id, step)
	require.NoError(t, err)
	step.Archived = &archived
	step.ActionKey = "archive"
	_, err = client.ArchiveMessage(ctx, id, step)
	require.NoError(t, err)
	assert.EqualValues(t, 4, provider.writes.Load())
	step.ActionKey = "fresh"
	_, err = client.ArchiveMessage(ctx, id, step)
	require.NoError(t, err)
	assert.EqualValues(t, 5, provider.writes.Load())
}

func TestProviderActionGrantIsolation(t *testing.T) {
	_, source, id, _, url, owner, provider := newArchiveDaemon(t)
	ctx := t.Context()
	var tokenIDs []string
	issue := func(permission, sender string) *daemonclient.Client {
		token, err := owner.IssueAgentToken(ctx, "fixture", []string{permission}, []int64{source.ID}, nil, map[int64][]string{source.ID: {sender}}, time.Time{})
		require.NoError(t, err)
		tokenIDs = append(tokenIDs, token.ID)
		client, err := daemonclient.New(daemonclient.Config{URL: url, AgentToken: token.Secret, AllowInsecure: true})
		require.NoError(t, err)
		t.Cleanup(func() { assert.NoError(t, client.Close()) })
		return client
	}
	one := issue("message.archive", "codes@example.test")
	two := issue("message.archive", "codes@example.test")
	other := issue("message.archive", "other@example.test")
	reader := issue("message.read", "codes@example.test")
	archived := true
	for i, client := range []*daemonclient.Client{one, two, owner} {
		provider.reject.Store(i == 0)
		_, err := client.ArchiveMessage(ctx, id, emailtags.ArchiveChange{ActionKey: "shared", Archived: &archived})
		if i == 0 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
	}
	calls := provider.connects.Load()
	seen := map[string]string{}
	for offset := range 3 {
		page, err := owner.ListProviderActions(ctx, emailtags.ActionQuery{Key: "shared", Limit: 1, Offset: offset})
		require.NoError(t, err)
		require.Len(t, page.Actions, 1)
		r := page.Actions[0]
		seen[r.Actor] = r.Status
	}
	assert.Equal(t, map[string]string{"grant:" + tokenIDs[0]: emailtags.Failed, "grant:" + tokenIDs[1]: emailtags.Applied, "owner": emailtags.Applied}, seen)
	missing, err := owner.ListProviderActions(ctx, emailtags.ActionQuery{Key: "other", Limit: 1})
	require.NoError(t, err)
	assert.Empty(t, missing.Actions)
	q := emailtags.ActionQuery{MessageID: id, Key: "shared", Limit: 1}
	_, err = reader.ListProviderActions(ctx, q)
	require.Error(t, err)
	list, err := one.ListProviderActions(ctx, q)
	require.NoError(t, err)
	require.Len(t, list.Actions, 1)
	assert.Equal(t, "grant:"+tokenIDs[0], list.Actions[0].Actor)
	assert.Equal(t, emailtags.Failed, list.Actions[0].Status)
	_, err = other.ListProviderActions(ctx, q)
	require.Error(t, err)
	q.Offset = 1
	list, err = one.ListProviderActions(ctx, q)
	require.NoError(t, err)
	assert.Empty(t, list.Actions)
	_, err = one.ListProviderActions(ctx, emailtags.ActionQuery{Failed: true, Limit: 1})
	require.Error(t, err)
	require.NoError(t, owner.RevokeAgentToken(ctx, tokenIDs[0]))
	_, err = one.ListProviderActions(ctx, q)
	require.Error(t, err)
	_, err = one.ArchiveMessage(ctx, id, emailtags.ArchiveChange{ActionKey: "shared", Archived: &archived})
	require.Error(t, err)
	assert.Equal(t, calls, provider.connects.Load())
}

func TestProviderActionNegativeRead(t *testing.T) {
	s := testutil.NewTestStore(t)
	ctx := t.Context()
	action := emailtags.Action{Key: "partial", Kind: "tags", Provider: "msmail", Add: []string{"Next"}, Remove: []string{"Old"}}
	calls := 0
	run := func(dispatch bool) (*emailtags.MessageTagResult, error) {
		calls++
		snapshot := &emailtags.MessageTagResult{Provider: "msmail", Verified: true, Tags: []string{"next", "Old"}}
		switch calls {
		case 1:
			require.True(t, dispatch)
			return nil, emailtags.Failure("remote_unknown", "partial", nil, nil)
		case 2:
			snapshot.Verified = false
			require.False(t, dispatch)
		case 3:
			require.False(t, dispatch)
		case 4:
			require.True(t, dispatch)
			snapshot.Tags = []string{"next"}
		}
		return snapshot, verifyAction(action, snapshot, dispatch)
	}
	for _, status := range []string{emailtags.Unknown, emailtags.Unknown, emailtags.Failed, emailtags.Applied, emailtags.Applied} {
		_, r, err := runProviderAction(ctx, s, "owner", action, run)
		require.NotNil(t, r)
		assert.Equal(t, status, r.Status)
		if status == emailtags.Applied {
			require.NoError(t, err)
			assert.Equal(t, 2, r.Attempts)
		} else {
			require.Error(t, err)
		}
	}
	assert.Equal(t, 4, calls)
}

func TestProviderActionFinalizationFailure(t *testing.T) {
	s := testutil.NewSQLiteTestStore(t)
	ctx := t.Context()
	_, err := s.DB().ExecContext(ctx, `CREATE TRIGGER reject_receipt BEFORE UPDATE ON provider_actions WHEN NEW.status='applied' BEGIN SELECT RAISE(ABORT,'fixture'); END`)
	require.NoError(t, err)
	action := emailtags.Action{Key: "finalize", Kind: "archive"}
	_, r, err := runProviderAction(ctx, s, "owner", action, func(bool) (*emailtags.ArchiveResult, error) { return &emailtags.ArchiveResult{Verified: true}, nil })
	require.ErrorContains(t, err, "remote_unknown")
	require.NotNil(t, r)
	assert.Equal(t, emailtags.Unknown, r.Status)
	_, dispatch, err := s.BeginProviderActionContext(ctx, "owner", action)
	require.NoError(t, err)
	assert.False(t, dispatch)
}

type actionListFixture struct {
	emailtags.ActionList

	calls int
	query emailtags.ActionQuery
}

func (f *actionListFixture) ListProviderActions(_ context.Context, q emailtags.ActionQuery) (*emailtags.ActionList, error) {
	f.calls++
	f.query = q
	return &f.ActionList, nil
}

func TestProviderActionCLI(t *testing.T) {
	f := &actionListFixture{}
	keys := []string{"a b", "a\tb", "a\nb"}
	for i, key := range keys {
		f.Actions = append(f.Actions, emailtags.Receipt{MessageID: int64(i + 1), Key: key, Status: emailtags.Failed})
	}
	for _, tc := range []struct{ flag, value, want string }{
		{"--message", "0", "--message must be a positive archived message ID"},
		{"--message", "-1", "--message must be a positive archived message ID"},
		{"--limit", "0", "--limit must be between 1 and 100"},
		{"--limit", "101", "--limit must be between 1 and 100"},
	} {
		cmd := newProviderActionsCommand(f)
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs([]string{"--failed", tc.flag, tc.value})
		require.ErrorContains(t, cmd.ExecuteContext(t.Context()), tc.want)
	}
	require.Zero(t, f.calls)
	cmd := newProviderActionsCommand(f)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--failed"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Equal(t, emailtags.ActionQuery{Failed: true, Limit: 50}, f.query)
	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	require.Len(t, lines, len(keys))
	for i, line := range lines {
		fields := strings.Split(line, "\t")
		require.Len(t, fields, 7)
		key, err := strconv.Unquote(fields[2])
		require.NoError(t, err)
		assert.Equal(t, keys[i], key)
		assert.Equal(t, emailtags.Failed, fields[4])
	}

	f.Actions = nil
	for _, actor := range []string{"owner", "grant:one", "grant:two"} {
		f.Actions = append(f.Actions, emailtags.Receipt{MessageID: 7, Key: "shared", Actor: actor})
	}
	out.Reset()
	cmd = newProviderActionsCommand(f)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--action-key", "shared"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Equal(t, emailtags.ActionQuery{Key: "shared", Limit: 50}, f.query)
	for _, receipt := range f.Actions {
		assert.Contains(t, out.String(), receipt.Actor)
	}

	f.Actions = f.Actions[:1]
	out.Reset()
	cmd = newProviderActionsCommand(f)
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--message", "7", "--limit", "1", "--json"})
	require.NoError(t, cmd.ExecuteContext(t.Context()))
	assert.Equal(t, emailtags.ActionQuery{MessageID: 7, Limit: 1}, f.query)
	var decoded emailtags.ActionList
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	assert.Equal(t, f.ActionList, decoded)
}
