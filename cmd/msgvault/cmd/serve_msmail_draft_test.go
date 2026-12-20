package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestMSMailDraftCompose(t *testing.T) {
	st := testutil.NewTestStore(t)
	const owner = "owner@example.test"
	src, err := st.GetOrCreateSource(sourceTypeMSMail, owner)
	require.NoError(t, err)
	require.NoError(t, st.AddAccountIdentity(src.ID, owner, "manual"))
	cfg := lifecycleTestConfig(t.TempDir())
	tokenPath := microsoft.NewGraphMailManager("", "", "", cfg.TokensDir(), nil).TokenPath(owner)
	var primary atomic.Value
	primary.Store(owner)
	var requests, posts, failureStatus atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		switch r.URL.Path {
		case "/me":
			assert.Equal(t, http.MethodGet, r.Method)
			assert.NoError(t, json.MarshalWrite(w, map[string]any{"mail": primary.Load(), "userPrincipalName": owner, "proxyAddresses": []string{"smtp:" + owner}}))
		case "/me/messages":
			posts.Add(1)
			assert.Equal(t, http.MethodPost, r.Method)
			assert.Contains(t, r.Header.Get("Prefer"), `IdType="ImmutableId"`)
			var payload map[string]any
			assert.NoError(t, json.UnmarshalRead(r.Body, &payload))
			assert.NotContains(t, payload, "sender")
			assert.NotContains(t, payload, "from")
			assert.Equal(t, "Résumé", payload["subject"])
			body, _ := payload["body"].(map[string]any)
			assert.Equal(t, "Text", body["contentType"])
			content, _ := body["content"].(string)
			assert.Equal(t, "Hello\n世界", strings.ReplaceAll(content, "\r\n", "\n"))
			assert.Equal(t, []any{map[string]any{"emailAddress": map[string]any{"name": "Zoë", "address": "to@example.test"}}, map[string]any{"emailAddress": map[string]any{"address": "two@example.test"}}}, payload["toRecipients"])
			for role, address := range map[string]string{"ccRecipients": "copy@example.test", "bccRecipients": "hidden@example.test"} {
				assert.Equal(t, []any{map[string]any{"emailAddress": map[string]any{"address": address}}}, payload[role])
			}
			if status := failureStatus.Load(); status != 0 {
				w.WriteHeader(int(status))
				_, _ = w.Write([]byte(`{"error":{"code":"InvalidRecipient","message":"hidden@example.test"}}`))
				return
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":"immutable-1","changeKey":"key-1","isDraft":true}`))
		default:
			assert.Fail(t, "unexpected Graph request", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(srv.Close)
	a := &storeAPIAdapter{store: st, config: cfg, microsoftTagClientFactory: func(_ context.Context, _ *store.Source, write bool) (*msmail.Client, error) {
		assert.True(t, write)
		return msmail.NewClient(srv.URL, func(context.Context) (string, error) { return "synthetic", nil }, 1000), nil
	}}
	args := []string{"draft-compose", "--source-id", strconv.FormatInt(src.ID, 10), "--to", "Zoë <to@example.test>", "--to", "two@example.test", "--cc", "copy@example.test", "--bcc", "hidden@example.test", "--subject", "Résumé", "--json"}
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
	writeGraphMailScopes(t, tokenPath, microsoft.GraphMailScopes())
	refused("insufficient_scope")
	writeGraphMailScopes(t, tokenPath, microsoft.GraphMailWriteScopes())
	_, err = lintRun(t, a, &agentgrant.Grant{}, args...)
	require.Error(t, err)
	refused("invalid_from", "--from", "alias@example.test")
	require.NoError(t, st.AddAccountIdentity(src.ID, "alias@example.test", "manual"))
	refused("invalid_from", "--from", "alias@example.test")
	refused("invalid_from", "--from", "Other Name <"+owner+">")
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
	assert.Zero(t, requests.Load())
	for _, mail := range []string{"", "other@example.test"} {
		primary.Store(mail)
		refused("invalid_from", "--body", "test")
	}
	assert.Zero(t, posts.Load())
	primary.Store("OWNER@example.test")
	events, err = compose("--body", "Hello\n世界")
	require.NoError(t, err)
	created := lintObject(t, events)
	id, ok := created["draft_id"].(string)
	require.True(t, ok)
	assert.NotEqual(t, "immutable-1", id)
	assert.Equal(t, float64(1), created["revision"])
	assert.Equal(t, "immutable-1", created["provider_id"])
	assert.Equal(t, "key-1", created["change_key"])
	assert.EqualValues(t, 1, posts.Load())

	// A duplicate provider receipt forces local failure after remote success.
	events, err = compose("--body", "Hello\n世界")
	require.Error(t, err)
	failure := lintObject(t, events)
	assert.Equal(t, "remote_accepted_local_failed", failure["status"])
	assert.Equal(t, "immutable-1", failure["provider_id"])
	assert.Equal(t, "key-1", failure["change_key"])
	assert.NotContains(t, failure, "draft_id")
	assert.EqualValues(t, 2, posts.Load())

	for _, tc := range []struct {
		status int32
		want   string
	}{
		{http.StatusBadRequest, "remote_rejected"},
		{http.StatusForbidden, "remote_rejected"},
		{http.StatusBadGateway, "remote_unknown"},
	} {
		failureStatus.Store(tc.status)
		count := posts.Load()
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
		assert.Equal(t, count+1, posts.Load())
	}
	before := requests.Load()
	require.NoError(t, os.Remove(tokenPath))
	a.msmailDraftPolicy = nil
	into, err := st.GetOrCreateSource(sourceTypeMSMail, "live@example.test")
	require.NoError(t, err)
	for _, dryRun := range []bool{true, false} {
		_, err = st.MergeSourcesContext(t.Context(), store.MergeSourcesRequest{
			FromSourceID: src.ID, IntoSourceID: into.ID, DryRun: dryRun,
		})
		require.NoError(t, err)
	}
	events, err = lintRun(t, a, nil, "draft-get", id, "--json")
	require.NoError(t, err)
	saved := lintObject(t, events)
	assert.Equal(t, "creation", saved["revision_kind"])
	assert.Equal(t, float64(1), saved["revision"])
	content, ok := saved["content"].(string)
	require.True(t, ok)
	assert.Equal(t, "Hello\n世界", strings.ReplaceAll(content, "\r\n", "\n"))
	assert.Equal(t, float64(src.ID), saved["source_id"])
	assert.Equal(t, "immutable-1", saved["provider_id"])
	assert.Contains(t, saved["raw_mime"], "From: <"+owner+">")
	assert.Contains(t, saved["raw_mime"], "hidden@example.test")
	assert.Contains(t, saved["raw_mime"], "=E4=B8=96=E7=95=8C")
	events, err = lintRun(t, a, nil, "draft-get", id)
	require.NoError(t, err)
	require.NotEmpty(t, events)
	assert.Contains(t, events[0].Data, "creation revision 1")
	assert.Contains(t, events[0].Data, "Subject: Résumé")
	assert.Contains(t, events[0].Data, "Hello\n世界")
	assert.NotContains(t, events[0].Data, "quoted-printable")
	_, err = lintRun(t, a, nil, "draft-get", "immutable-1")
	require.Error(t, err)
	_, err = lintRun(t, a, &agentgrant.Grant{}, "draft-get", id)
	require.Error(t, err)
	_, err = lintRun(t, a, nil, "draft-delete", id, "--revision", "1")
	require.Error(t, err)
	assert.Equal(t, before, requests.Load())
}

func TestMSMailDraftLostOutput(t *testing.T) {
	st := testutil.NewTestStore(t)
	cfg := lifecycleTestConfig(t.TempDir())
	manager := microsoft.NewGraphMailManager("", "", "", cfg.TokensDir(), nil)
	a := &storeAPIAdapter{store: st, config: cfg}
	var ids []string
	mailboxes := []string{"first@example.test", "second@example.test"}
	bodies := []string{"Confidential", "Confidential 日本語"}
	for _, mailbox := range mailboxes {
		src, err := st.GetOrCreateSource(sourceTypeMSMail, mailbox)
		require.NoError(t, err)
		require.NoError(t, st.AddAccountIdentity(src.ID, mailbox, "manual"))
		writeGraphMailScopes(t, manager.TokenPath(mailbox), microsoft.GraphMailWriteScopes())
		a.msmailDraftPolicy = append(a.msmailDraftPolicy, config.GmailDraftSource{SourceID: src.ID, Enabled: true})
	}
	var posts atomic.Int32
	for i, policy := range a.msmailDraftPolicy {
		var log strings.Builder
		a.logger = slog.New(slog.NewJSONHandler(&log, nil))
		a.microsoftTagClientFactory = func(_ context.Context, source *store.Source, _ bool) (*msmail.Client, error) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/me":
					assert.NoError(t, json.MarshalWrite(w, map[string]string{"mail": source.Identifier}))
				case "/me/messages":
					posts.Add(1)
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"id":"same-provider-id","changeKey":"private-key","isDraft":true}`))
				default:
					assert.Fail(t, "unexpected Graph request", r.URL.Path)
				}
			}))
			t.Cleanup(srv.Close)
			return msmail.NewClient(srv.URL, func(context.Context) (string, error) { return "synthetic", nil }, 1000), nil
		}
		ctx, cancel := context.WithCancel(t.Context())
		req := api.CLIRunRequest{Args: []string{"draft-compose", "--source-id", strconv.FormatInt(policy.SourceID, 10), "--to", "to@example.test", "--subject", "Private", "--body", bodies[i], "--json"}}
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
		id, ok := record["draft_id"].(string)
		require.True(t, ok)
		require.NotEmpty(t, id)
		assert.NotContains(t, ids, id)
		ids = append(ids, id)
		require.NoError(t, os.Remove(manager.TokenPath(mailboxes[i])))
		delete(record, "time")
		assert.Equal(t, map[string]any{"level": "ERROR", "msg": "Graph draft saved", "draft_id": id}, record)
		a.microsoftTagClientFactory = func(context.Context, *store.Source, bool) (*msmail.Client, error) {
			assert.Fail(t, "offline draft get requested a Graph client")
			return nil, errors.New("offline")
		}
		events, err := lintRun(t, a, nil, "draft-get", id, "--json")
		require.NoError(t, err)
		saved := lintObject(t, events)
		assert.Equal(t, float64(policy.SourceID), saved["source_id"])
		assert.Equal(t, "same-provider-id", saved["provider_id"])
		assert.Contains(t, saved["raw_mime"], "Confidential")
		assert.Equal(t, bodies[i], saved["content"])
		events, err = lintRun(t, a, nil, "draft-get", id)
		require.NoError(t, err)
		require.NotEmpty(t, events)
		assert.Contains(t, events[0].Data, "From: "+mailboxes[i])
		assert.True(t, strings.HasSuffix(events[0].Data, "\n\n"+bodies[i]+"\n"))
	}
	assert.EqualValues(t, 2, posts.Load())
}
