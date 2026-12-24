package cmd

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
)

func runIdentityLinkCLI(ctx context.Context, t *testing.T, action string, args ...string) (string, error) {
	t.Helper()
	path := []string{"identity", action}
	registered, rest, err := rootCmd.Find(path)
	require.NoError(t, err)
	require.Empty(t, rest)
	cmd := cloneCommandDefinition(registered, action)
	// Cloned flags share the registered command's bound values.
	flag := cmd.Flags().Lookup("json")
	require.NotNil(t, flag)
	previous := flag.Value.String()
	defer func() { require.NoError(t, flag.Value.Set(previous)) }()
	require.NoError(t, flag.Value.Set(flag.DefValue))

	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(io.Discard)
	cmd.SetArgs(args)
	cmd.SilenceUsage = true
	err = cmd.ExecuteContext(ctx)
	return out.String(), err
}

func TestIdentityLinkCLI(t *testing.T) {
	const ready = `{"identity_revision":9,"cache_state":"ready"}`
	const stale = `{"identity_revision":10,"cache_state":"stale"}`
	for _, tc := range []struct {
		action, path, response, text string
	}{
		{"link", "/api/v1/identity/links", ready, "Identity revision: 9\nCache: ready\n"},
		{"unlink", "/api/v1/identity/unlinks", stale, "Identity revision: 10\nCache: stale\n"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				assert.Equal(t, http.MethodPost, r.Method)
				assert.Equal(t, tc.path, r.URL.RequestURI())
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, `{"participant_a":42,"participant_b":17}`, string(body))
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			t.Cleanup(server.Close)
			ctx := configureRemoteDaemonForTest(t, server.URL)
			out, err := runIdentityLinkCLI(ctx, t, tc.action, "42", "17")
			require.NoError(t, err)
			assert.Equal(t, tc.text, out)
			assert.Equal(t, int32(1), calls.Load())

			out, err = runIdentityLinkCLI(ctx, t, tc.action, "42", "17", "--json")
			require.NoError(t, err)
			assert.JSONEq(t, tc.response, out)
			assert.Equal(t, int32(2), calls.Load())
		})
	}

	t.Run("invalid pairs", func(t *testing.T) {
		var calls atomic.Int32
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			calls.Add(1)
			w.WriteHeader(http.StatusBadRequest)
		}))
		t.Cleanup(server.Close)
		ctx := configureRemoteDaemonForTest(t, server.URL)
		for _, action := range []string{"link", "unlink"} {
			for _, tc := range []struct{ a, b, want string }{
				{"bad", "2", "positive integer"},
				{"1", "9223372036854775808", "positive integer"},
				{"0", "2", "positive integer"},
				{"1", "-2", "positive integer"},
				{"17", "017", "duplicate participant ID"},
			} {
				_, err := runIdentityLinkCLI(ctx, t, action, "--", tc.a, tc.b)
				require.ErrorContains(t, err, tc.want)
			}
			_, err := runIdentityLinkCLI(ctx, t, action, "1")
			require.Error(t, err)
			_, err = runIdentityLinkCLI(ctx, t, action, "1", "2", "3")
			require.Error(t, err)
		}
		assert.Zero(t, calls.Load())
	})

	for _, tc := range []struct {
		action, code string
		status       int
	}{
		{"link", "person_binding_conflict", http.StatusConflict},
		{"unlink", "forbidden", http.StatusForbidden},
	} {
		t.Run(tc.code, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":"`+tc.code+`","message":"Cannot change link"}`)
			}))
			t.Cleanup(server.Close)
			ctx := configureRemoteDaemonForTest(t, server.URL)
			out, err := runIdentityLinkCLI(ctx, t, tc.action, "1", "2", "--json")
			var apiErr *daemonclient.APIError
			require.ErrorAs(t, err, &apiErr)
			assert.Equal(t, tc.status, apiErr.Status)
			assert.Equal(t, tc.code, apiErr.Code)
			assert.Empty(t, out)
			assert.Equal(t, int32(1), calls.Load())
		})
	}
}
