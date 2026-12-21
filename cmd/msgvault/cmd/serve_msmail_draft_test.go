package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/microsoft"
	"go.kenn.io/msgvault/internal/msmail"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type msmailDraftFixture struct {
	adapter       *storeAPIAdapter
	source        *store.Source
	tokenPath     string
	primary       atomic.Value
	requests      atomic.Int32
	posts         atomic.Int32
	failureStatus atomic.Int32
}

func newMSMailDraftFixture(t *testing.T, owner string, checkPost func(map[string]any)) *msmailDraftFixture {
	t.Helper()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource(sourceTypeMSMail, owner)
	require.NoError(t, err)
	require.NoError(t, st.AddAccountIdentity(src.ID, owner, "manual"))
	cfg := lifecycleTestConfig(t.TempDir())
	tokenPath := microsoft.NewGraphMailManager("", "", "", cfg.TokensDir(), nil).TokenPath(owner)
	f := &msmailDraftFixture{source: src, tokenPath: tokenPath}
	f.primary.Store(owner)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.requests.Add(1)
		switch r.URL.Path {
		case "/me":
			assert.Equal(t, http.MethodGet, r.Method)
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"mail": f.primary.Load(), "userPrincipalName": owner, "proxyAddresses": []string{"smtp:" + owner}}))
		case "/me/messages":
			n := strconv.Itoa(int(f.posts.Add(1)))
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Contains(t, r.Header.Get("Prefer"), `IdType="ImmutableId"`)
			var payload map[string]any
			assert.NoError(t, json.UnmarshalRead(r.Body, &payload))
			assert.NotContains(t, payload, "sender")
			assert.NotContains(t, payload, "from")
			checkPost(payload)
			if status := f.failureStatus.Load(); status != 0 {
				w.WriteHeader(int(status))
				_, _ = w.Write([]byte(`{"error":{"code":"InvalidRecipient","message":"hidden@example.test"}}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			assert.NoError(t, json.MarshalWrite(w, map[string]any{
				"id": "immutable-" + n, "changeKey": "key-" + n, "isDraft": true,
			}))
		default:
			assert.Fail(t, "unexpected Graph request", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	f.adapter = &storeAPIAdapter{store: st, config: cfg, microsoftTagClientFactory: func(_ context.Context, _ *store.Source, write bool) (*msmail.Client, error) {
		assert.True(t, write)
		return msmail.NewClient(srv.URL, func(context.Context) (string, error) { return "synthetic", nil }, 1000), nil
	}}
	return f
}

func TestMSMailDraftCompose(t *testing.T) {
	const owner = "owner@example.test"
	f := newMSMailDraftFixture(t, owner, func(payload map[string]any) {
		assert.Equal(t, "Résumé", payload["subject"])
		body, _ := payload["body"].(map[string]any)
		assert.Equal(t, "Text", body["contentType"])
		content, _ := body["content"].(string)
		assert.Equal(t, "Hello\n世界", strings.ReplaceAll(content, "\r\n", "\n"))
		assert.Equal(t, []any{map[string]any{"emailAddress": map[string]any{"name": "Zoë", "address": "to@example.test"}}, map[string]any{"emailAddress": map[string]any{"name": "alice@example.test, Bob", "address": "two@example.test"}}}, payload["toRecipients"])
		for role, address := range map[string]string{"ccRecipients": "copy@example.test", "bccRecipients": "hidden@example.test"} {
			assert.Equal(t, []any{map[string]any{"emailAddress": map[string]any{"address": address}}}, payload[role])
		}
	})
	a, src := f.adapter, f.source
	st := a.store
	args := []string{"draft-compose", "--source-id", strconv.FormatInt(src.ID, 10), "--to", "Zoë <to@example.test>", "--to", `"alice@example.test, Bob" <two@example.test>`, "--cc", "copy@example.test", "--bcc", "hidden@example.test", "--subject", "Résumé", "--json"}
	compose := func(extra ...string) ([]api.CLIRunEvent, error) { return lintRun(t, a, nil, append(args, extra...)...) }
	refused := func(code string, extra ...string) {
		t.Helper()
		_, err := compose(extra...)
		var coded *api.CLIRunCodedError
		require.ErrorAs(t, err, &coded)
		assert.Equal(t, code, coded.Code)
	}
	refused("draft_disabled")
	a.msmailDraftPolicy = []config.GmailDraftSource{{SourceID: src.ID, Enabled: true}}
	writeGraphMailScopes(t, f.tokenPath, microsoft.GraphMailScopes())
	refused("insufficient_scope")
	writeGraphMailScopes(t, f.tokenPath, microsoft.GraphMailWriteScopes())
	grant := &agentgrant.Grant{
		ID:          "graph-grant",
		Permissions: []agentgrant.Permission{agentgrant.PermissionDraftCreate},
		Sources:     []agentgrant.SourceRef{{ID: src.ID, Type: src.SourceType, Identifier: owner, SenderKeys: []string{owner}}},
	}
	composeArgs := slices.Concat(args, []string{"--body", "Hello\n世界"})
	_, err := lintRun(t, a, grant, composeArgs...)
	var denied *api.CLIRunCodedError
	require.ErrorAs(t, err, &denied)
	assert.Equal(t, "not_permitted", denied.Code)
	require.EqualError(t, denied.Err, "drafts in Graph require owner access")
	refused("invalid_from", "--from", "alias@example.test")
	require.NoError(t, st.AddAccountIdentity(src.ID, "alias@example.test", "manual"))
	refused("invalid_from", "--from", "alias@example.test")
	refused("invalid_from", "--from", "Other Name <"+owner+">")
	refused("invalid_from", "--from", "<"+owner+">")
	refused("invalid_from", "--from", owner+",")
	refused("draft_lint_failed", "--strict", "--body", "Hi FIRST_NAME")
	events, err := compose("--validate-only", "--body", "Hi FIRST_NAME")
	require.NoError(t, err)
	require.NotEmpty(t, events)
	assert.Contains(t, events[0].Data, "hidden@example.test")
	assert.Contains(t, events[0].Data, "warnings")
	lock, err := st.AcquireSyncExecutionContext(t.Context(), src.ID)
	require.NoError(t, err)
	refused("sync_active", "--body", "test")
	require.NoError(t, lock.Release())
	assert.Zero(t, f.requests.Load())
	for _, mail := range []string{
		"", "other@example.test", "Owner <" + owner + ">", "<" + owner + ">",
		owner + ", other@example.test", owner + "\r\n", "\t" + owner, "bad address@example.test",
	} {
		f.primary.Store(mail)
		refused("invalid_from", "--body", "test")
	}
	assert.Zero(t, f.posts.Load())
	f.primary.Store("OWNER@example.test")
	events, err = compose("--body", "Hello\n世界")
	require.NoError(t, err)
	created := lintObject(t, events)
	id, ok := created["draft_id"].(string)
	require.True(t, ok)
	assert.NotEqual(t, "immutable-1", id)
	assert.InDelta(t, 1, created["revision"], 0)
	assert.Equal(t, "immutable-1", created["provider_id"])
	assert.Equal(t, "key-1", created["change_key"])
	assert.EqualValues(t, 1, f.posts.Load())

	before := f.requests.Load()
	_, err = lintRun(t, a, grant, "draft-get", id)
	require.EqualError(t, err, "not_permitted")
	_, err = lintRun(t, a, nil, "draft-delete", id, "--revision", "1")
	require.EqualError(t, err, "not_supported")
	assert.Equal(t, before, f.requests.Load())

	// Temporarily limit the store to one draft per source to fail the next insert.
	_, err = st.DB().ExecContext(t.Context(), "CREATE UNIQUE INDEX fail_graph_insert ON msmail_drafts (source_id)")
	require.NoError(t, err)
	events, err = compose("--body", "Hello\n世界")
	require.EqualError(t, err, "remote_accepted_local_failed")
	failure := lintObject(t, events)
	assert.Equal(t, "remote_accepted_local_failed", failure["status"])
	assert.Equal(t, "immutable-2", failure["provider_id"])
	assert.Equal(t, "key-2", failure["change_key"])
	assert.NotContains(t, failure, "draft_id")
	_, err = st.DB().ExecContext(t.Context(), "DROP INDEX fail_graph_insert")
	require.NoError(t, err)

	var recoveryIDs []string
	for i := range 2 {
		var log strings.Builder
		a.logger = slog.New(slog.NewJSONHandler(&log, nil))
		ctx, cancel := context.WithCancel(t.Context())
		req := api.CLIRunRequest{Args: composeArgs}
		err := a.RunCLICommand(ctx, req, func(api.CLIRunEvent) error {
			if i == 0 {
				return errors.New("private output error")
			}
			cancel() // A buffered write can succeed after disconnect.
			return nil
		})
		cancel()
		if i == 0 {
			var coded *api.CLIRunCodedError
			require.ErrorAs(t, err, &coded)
			assert.Equal(t, "output_failed", coded.Code)
			assert.NotContains(t, coded.Err.Error(), "private output error")
		} else {
			require.NoError(t, err)
		}

		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(log.String()), &record))
		recovered, ok := record["draft_id"].(string)
		require.True(t, ok)
		require.NotEmpty(t, recovered)
		assert.NotEqual(t, id, recovered)
		assert.NotContains(t, recoveryIDs, recovered)
		recoveryIDs = append(recoveryIDs, recovered)
		delete(record, "time")
		assert.Equal(t, map[string]any{"level": "ERROR", "msg": "Graph draft saved", "draft_id": recovered}, record)
	}

	for _, tc := range []struct {
		status int32
		want   string
	}{
		{http.StatusBadRequest, "remote_rejected"},
		{http.StatusBadGateway, "remote_unknown"},
	} {
		f.failureStatus.Store(tc.status)
		events, err = compose("--body", "Hello\n世界")
		var coded *api.CLIRunCodedError
		require.ErrorAs(t, err, &coded)
		assert.Equal(t, tc.want, coded.Code)
		require.Error(t, coded.Err)
		assert.NotContains(t, coded.Err.Error(), "hidden@example.test")
		result := lintObject(t, events)
		assert.Equal(t, tc.want, result["status"])
		assert.NotContains(t, result, "draft_id")
		if tc.want == "remote_unknown" {
			assert.Contains(t, result["guidance"], "Outlook Drafts")
		}
	}
	before = f.requests.Load()
	require.NoError(t, os.Remove(f.tokenPath))
	a.msmailDraftPolicy = nil
	into, err := st.GetOrCreateSource(sourceTypeMSMail, "live@example.test")
	require.NoError(t, err)
	for _, dryRun := range []bool{true, false} {
		_, err = st.MergeSourcesContext(t.Context(), store.MergeSourcesRequest{
			FromSourceID: src.ID, IntoSourceID: into.ID, DryRun: dryRun,
		})
		require.NoError(t, err)
	}
	for i, recovered := range recoveryIDs {
		events, err := lintRun(t, a, nil, "draft-get", recovered, "--json")
		require.NoError(t, err)
		saved := lintObject(t, events)
		assert.Equal(t, "immutable-"+strconv.Itoa(i+3), saved["provider_id"])
		assert.InDelta(t, src.ID, saved["source_id"], 0)
	}
	events, err = lintRun(t, a, nil, "draft-get", id, "--json")
	require.NoError(t, err)
	saved := lintObject(t, events)
	assert.Equal(t, "creation", saved["revision_kind"])
	assert.InDelta(t, 1, saved["revision"], 0)
	content, ok := saved["content"].(string)
	require.True(t, ok)
	assert.Equal(t, "Hello\n世界", strings.ReplaceAll(content, "\r\n", "\n"))
	assert.InDelta(t, src.ID, saved["source_id"], 0)
	assert.Equal(t, "immutable-1", saved["provider_id"])
	assert.Contains(t, saved["raw_mime"], "From: <"+owner+">")
	assert.Contains(t, saved["raw_mime"], "hidden@example.test")
	assert.Contains(t, saved["raw_mime"], "=E4=B8=96=E7=95=8C")
	events, err = lintRun(t, a, nil, "draft-get", id)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	assert.Contains(t, events[0].Data, "creation revision 1")
	assert.Contains(t, events[0].Data, `To: Zoë <to@example.test>, "alice@example.test, Bob" <two@example.test>`+"\n")
	assert.Contains(t, events[0].Data, "Subject: Résumé")
	assert.Contains(t, events[0].Data, "From: "+owner)
	assert.True(t, strings.HasSuffix(events[0].Data, "\n\nHello\n世界\n"))
	assert.NotContains(t, events[0].Data, "quoted-printable")
	_, err = lintRun(t, a, nil, "draft-get", "immutable-1")
	require.EqualError(t, err, "draft_not_found")
	assert.Equal(t, before, f.requests.Load())
}

func TestMSMailDraftRecipientOnly(t *testing.T) {
	const (
		owner = `"Draft Owner"@example.test`
		to    = `"Sales Team"@example.test`
		cc    = `"Copy Desk"@example.test`
		bcc   = `"Blind Copy"@example.test`
	)
	f := newMSMailDraftFixture(t, owner, func(payload map[string]any) {
		assert.Equal(t, []any{map[string]any{"emailAddress": map[string]any{"name": "Zoë", "address": to}}}, payload["toRecipients"])
		for role, address := range map[string]string{"ccRecipients": cc, "bccRecipients": bcc} {
			assert.Equal(t, []any{map[string]any{"emailAddress": map[string]any{"address": address}}}, payload[role])
		}
	})
	a := f.adapter
	a.msmailDraftPolicy = []config.GmailDraftSource{{SourceID: f.source.ID, Enabled: true}}
	writeGraphMailScopes(t, f.tokenPath, microsoft.GraphMailWriteScopes())
	args := []string{"draft-compose", "--source-id", strconv.FormatInt(f.source.ID, 10),
		"--to", "Zoë <" + to + ">", "--cc", cc, "--bcc", bcc}
	for _, asJSON := range []bool{false, true} {
		bad := slices.Concat(args, []string{"--subject", "=?UTF-8?Q?Hello?="})
		if asJSON {
			bad = append(bad, "--json")
		}
		events, err := lintRun(t, a, nil, bad...)
		require.EqualError(t, err, "invalid_args")
		require.Len(t, events, 1)
		assert.Equal(t, cliStreamStderr, events[0].Type)
		assert.NotContains(t, events[0].Data, "Hello")
		assert.NotContains(t, events[0].Data, "example.test")
		if asJSON {
			result := lintObject(t, events)
			assert.Equal(t, "refused", result["status"])
			assert.Contains(t, result["guidance"], "Rephrase --subject")
		} else {
			assert.Contains(t, events[0].Data, "the parsed Graph draft subject differs from --subject. Rephrase --subject")
		}
	}
	assert.Zero(t, f.requests.Load())

	events, err := lintRun(t, a, nil, append(args, "--validate-only")...)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	assert.Contains(t, events[0].Data, "to: "+to+"\ncc: "+cc+"\nbcc: "+bcc+"\n")
	assert.Zero(t, f.requests.Load())

	events, err = lintRun(t, a, nil, append(args, "--json")...)
	require.NoError(t, err)
	id, ok := lintObject(t, events)["draft_id"].(string)
	require.True(t, ok)
	assert.EqualValues(t, 1, f.posts.Load())
	events, err = lintRun(t, a, nil, "draft-get", id)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	assert.Contains(t, events[0].Data, "From: "+owner+"\nTo: Zoë <"+to+">\nCc: "+cc+"\nBcc: "+bcc+"\n")
	t.Run("empty content", func(t *testing.T) {
		events, err := lintRun(t, a, nil, "draft-get", id, "--json")
		require.NoError(t, err)
		content := lintObject(t, events)["content"]
		require.IsType(t, "", content)
		assert.Empty(t, content)
	})
}

func TestMSMailDraftImplicitReply(t *testing.T) {
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource(sourceTypeMSMail, "owner@example.test")
	require.NoError(t, err)
	require.NoError(t, st.AddAccountIdentity(src.ID, src.Identifier, "manual"))
	conv, err := st.EnsureConversation(t.Context(), src.ID, "thread", "Thread")
	require.NoError(t, err)
	id, err := st.UpsertMessage(&store.Message{
		SourceID: src.ID, ConversationID: conv, SourceMessageID: "parent", MessageType: "email",
	})
	require.NoError(t, err)
	a := &storeAPIAdapter{store: st, config: lifecycleTestConfig(t.TempDir())}
	_, err = lintRun(t, a, nil, "draft-reply", strconv.FormatInt(id, 10), "--body", "Reply")
	require.EqualError(t, err, "not_supported")
}
