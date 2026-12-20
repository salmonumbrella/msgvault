package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestPersonPaymentCLIThroughDaemon(t *testing.T) {
	f := storetest.New(t)
	person, _, err := f.Store.CreatePersonFromParticipant(f.EnsureParticipant("alex@example.com", "Alex", "example.com"))
	require.NoError(t, err)
	msg := f.PersistEmail(storetest.EmailSpec{From: "alex@example.com", SentAt: time.Unix(1000, 0)})
	cfg := testConfigValue()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = t.TempDir()
	srv := api.NewServer(cfg, &storeAPIAdapter{store: f.Store, config: cfg, logger: testLoggerValue()}, nil, testLoggerValue())
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	server := httptest.NewServer(srv.Router())
	t.Cleanup(server.Close)
	ctx := configureRemoteDaemonForTest(t, server.URL)
	personID := strconv.FormatInt(person.ID, 10)
	run := func(input string, args ...string) (string, error) {
		t.Helper()
		cmd := newPersonPaymentCmd()
		cmd.SetIn(strings.NewReader(input))
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SilenceUsage = true
		cmd.SilenceErrors = true
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(ctx)
		return out.String(), err
	}
	output, err := run("", "list", personID)
	require.NoError(t, err)
	assert.JSONEq(t, `{"versions":[]}`, output)
	input := fmt.Sprintf(`{"instructions":{"method":"venmo","handle":"@private-sentinel"},"message_id":%d}`, msg)
	unknown := strings.TrimSuffix(input, "}") + `,"private-sentinel":true}`
	for _, bad := range []string{
		unknown, input + " {}",
		strings.Replace(input, fmt.Sprintf(`"message_id":%d`, msg), `"message_id":"private-sentinel"`, 1),
		`{"instructions":{"method":"venmo","handle":"private-sentinel"},"message_id":-1}`,
	} {
		output, err = run(bad, "add", personID)
		require.Error(t, err)
		assert.NotContains(t, err.Error()+output, "private-sentinel")
	}
	mutate := func(input string, args ...string) string {
		t.Helper()
		out, err := run(input, args...)
		require.NoError(t, err)
		var result api.PersonPaymentResult
		require.NoError(t, json.Unmarshal([]byte(out), &result))
		require.Positive(t, result.ID)
		assert.JSONEq(t, fmt.Sprintf(`{"id":%d}`, result.ID), out)
		return strconv.FormatInt(result.ID, 10)
	}
	first := mutate(input, "add", personID)
	second := mutate(strings.Replace(input, "private-sentinel", "replacement", 1), "edit", personID, first)
	assert.NotEqual(t, first, second)
	assert.Equal(t, second, mutate("", "retire", personID, second))
	output, err = run("", "list", personID)
	require.NoError(t, err)
	var history api.PersonPaymentList
	require.NoError(t, json.Unmarshal([]byte(output), &history))
	require.Len(t, history.Versions, 2)
	// Both versions share an effective date, so the later ID sorts first in history.
	replacement, original := history.Versions[0], history.Versions[1]
	require.Equal(t, second, strconv.FormatInt(replacement.ID, 10))
	assert.NotNil(t, replacement.RetiredAt)
	assert.Equal(t, "@replacement", replacement.Instructions.Handle)
	assert.Equal(t, &replacement.ID, original.SupersededBy)
	assert.Equal(t, "@private-sentinel", original.Instructions.Handle)
	assert.Equal(t, "available", original.EvidenceStatus)
	assert.Equal(t, storetest.OwnerAddress, original.SourceIdentifier)
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		invalid := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/people/"+personID+"/payments/0", strings.NewReader(input))
		invalid.Header.Set("Content-Type", "application/json")
		denied := httptest.NewRecorder()
		srv.Router().ServeHTTP(denied, invalid)
		assert.Equal(t, http.StatusBadRequest, denied.Code)
		assert.Contains(t, denied.Body.String(), "invalid_version")
	}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v1/people/"+personID+"/payments", strings.NewReader(unknown))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	srv.Router().ServeHTTP(recorder, req)
	assert.Equal(t, http.StatusBadRequest, recorder.Code)
	assert.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	assert.NotContains(t, recorder.Body.String(), "private-sentinel")
}
