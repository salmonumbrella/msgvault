package cmd

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/zoomphone"
)

func TestImportZoomPhone(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.Data.DataDir = t.TempDir()
	const token = "example-private-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer "+token, r.Header.Get("Authorization"))
		if r.URL.Query().Get("next_page_token") != "" {
			http.Error(w, token, http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"call_elements":[{"call_element_id":"leg","direction":"inbound","caller_email":"ana@example.com","start_time":"2026-05-01T12:00:00Z","result":"answered","talk_time":120},{}],"next_page_token":"more"}`)
	}))
	t.Cleanup(srv.Close)
	old := newZoomPhoneClient
	t.Cleanup(func() { newZoomPhoneClient = old })
	newZoomPhoneClient = func(ctx context.Context, _ string, args []string) (*zoomphone.Client, error) {
		return zoomphone.NewClient(ctx, srv.URL, args)
	}
	run := func(args ...string) (string, error) {
		command := newImportZoomPhoneCmd()
		command.SetContext(withStoreResolverConfig(t, cfg))
		var output bytes.Buffer
		command.SetOut(&output)
		command.SetErr(&output)
		command.SetArgs(args)
		var err error
		logs := captureStderrDuring(t, func() { err = command.Execute() })
		return output.String() + logs, err
	}
	_, err := run([]string{}...)
	require.ErrorContains(t, err, "--account-email")
	args := []string{"--account-email", "owner@example.com"}
	_, err = run(args...)
	require.ErrorContains(t, err, "zoom_phone.token_command")
	cfg.ZoomPhone.TokenCommand = testutil.SecretCommand(t, "fail")
	output, err := run(args...)
	require.ErrorContains(t, err, "exited with status 7")
	assert.NotContains(t, output+err.Error(), "example-private")
	cfg.ZoomPhone.TokenCommand = append(testutil.SecretCommand(t, "echo"), token+"\n")
	output, err = run(args...)
	require.ErrorContains(t, err, "401")
	assert.NotContains(t, output+err.Error(), token)
	assert.Contains(t, output, "1 new, 0 already archived, 1 skipped")
	st, err := store.Open(cfg.DatabaseDSN())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	assert.Contains(t, query.KnownMessageTypes, store.MessageTypeZoomPhoneCall)
	assert.False(t, query.IsTextMessageType(store.MessageTypeZoomPhoneCall))
	hits, err := query.NewSQLiteEngine(st.DB()).Search(t.Context(), search.Parse("message_type:zoom_phone_call"), 10, 0)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Contains(t, hits[0].Subject, "inbound")
	assert.Contains(t, hits[0].Subject, "answered")
	assert.Contains(t, hits[0].Subject, "2m0s")
}
