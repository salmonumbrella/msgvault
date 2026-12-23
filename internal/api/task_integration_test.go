package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/taskclient"
)

func TestTaskIntegrationStatusAndTestStayServerSide(t *testing.T) {
	t.Parallel()
	var calls int
	var received taskclient.IntegrationConfig
	probe := TaskIntegrationProbe(func(_ context.Context, cfg taskclient.IntegrationConfig) taskclient.Status {
		calls++
		received = cfg
		return taskclient.Status{
			State:   taskclient.StateReady,
			Project: "test-project",
			Message: "Task integration is ready.",
		}
	})
	cfg := &config.Config{
		Server: config.ServerConfig{APIKey: "msgvault-test-api-key"},
		Integrations: config.IntegrationsConfig{Tasks: config.TaskIntegrationConfig{
			Enabled:        true,
			Endpoint:       "https://tasks.example.com",
			APIKey:         "upstream-secret-test-key",
			DefaultProject: "test-project",
		}},
	}
	srv := NewServerWithOptions(ServerOptions{
		Config:               cfg,
		Logger:               testLogger(),
		TaskIntegrationProbe: probe,
	})

	for _, test := range []struct {
		name   string
		method string
		path   string
	}{
		{name: "status", method: http.MethodGet, path: taskIntegrationStatusPath},
		{name: "test", method: http.MethodPost, path: taskIntegrationTestPath},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertions := assert.New(t)
			requirements := require.New(t)
			req := httptest.NewRequestWithContext(t.Context(), test.method, test.path, nil)
			req.Header.Set("X-Api-Key", "msgvault-test-api-key")
			resp := httptest.NewRecorder()

			srv.Router().ServeHTTP(resp, req)

			requirements.Equal(http.StatusOK, resp.Code, resp.Body.String())
			assertions.Equal("no-store", resp.Header().Get("Cache-Control"))
			var body TaskIntegrationStatusResponse
			requirements.NoError(json.Unmarshal(resp.Body.Bytes(), &body))
			assertions.Equal(taskclient.StateReady, body.State)
			assertions.Equal("test-project", body.Project)
			assertions.NotContains(resp.Body.String(), "upstream-secret-test-key")
			assertions.NotContains(resp.Body.String(), "tasks.example.com")
		})
	}

	assert.Equal(t, 2, calls)
	assert.Equal(t, "upstream-secret-test-key", received.APIKey)
	assert.Equal(t, "https://tasks.example.com", received.Endpoint)
}

func TestTaskIntegrationStatusMapsRuntimeConfigWithoutAmbientDiscovery(t *testing.T) {
	t.Parallel()
	var received taskclient.IntegrationConfig
	srv := NewServerWithOptions(ServerOptions{
		Config: &config.Config{
			Server: config.ServerConfig{},
			Integrations: config.IntegrationsConfig{Tasks: config.TaskIntegrationConfig{
				Enabled:        false,
				DefaultProject: "test-project",
			}},
		},
		Logger: testLogger(),
		TaskIntegrationProbe: func(_ context.Context, cfg taskclient.IntegrationConfig) taskclient.Status {
			received = cfg
			return taskclient.Status{State: taskclient.StateDisabled, Message: "Task integration is disabled."}
		},
	})
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, taskIntegrationStatusPath, nil)
	req.RemoteAddr = "127.0.0.1:32145"
	resp := httptest.NewRecorder()

	srv.Router().ServeHTTP(resp, req)

	require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
	assert.False(t, received.Enabled)
	assert.Empty(t, received.DescriptorPath)
}

func TestTaskConnectionSecret(t *testing.T) { //nolint:paralleltest // process environment
	t.Setenv("EXAMPLE_TASK_KEY", " test-value ")
	cfg := config.TaskIntegrationConfig{Enabled: true, APIKeyEnv: "EXAMPLE_TASK_KEY", DefaultProject: "  test-project  "}
	opts, err := taskClientConfig("tasks", cfg)
	require.NoError(t, err)
	assert.Equal(t, "test-value", opts.APIKey)
	cfg.APIKeyFile = filepath.Join(t.TempDir(), "missing")
	probe := func(context.Context, taskclient.IntegrationConfig) taskclient.Status {
		assert.Fail(t, "unexpected probe")
		return taskclient.Status{}
	}
	var logs bytes.Buffer
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	status := probeTaskIntegration(t.Context(), "tasks", cfg, probe)
	assert.Equal(t, taskclient.StateAuthenticationRequired, status.State)
	assert.Equal(t, "test-project", status.Project)
	assert.NotContains(t, status.Message, cfg.APIKeyFile)
	assert.Contains(t, logs.String(), "integrations.tasks.api_key_file")
	logs.Reset()
	_, err = connectKata(t.Context(), cfg)
	require.ErrorIs(t, err, taskclient.ErrAuthenticationRequired)
	assert.Contains(t, logs.String(), "integrations.kata.api_key_file")
	backend := taskLinkBackend{config: cfg}
	_, _, err = backend.connect(t.Context())
	require.ErrorIs(t, err, taskclient.ErrAuthenticationRequired)
	cfg.Enabled = false
	opts, err = taskClientConfig("tasks", cfg)
	require.NoError(t, err)
	assert.Empty(t, opts.APIKey)
	opts, err = taskClientConfig("tasks", config.TaskIntegrationConfig{Enabled: true})
	require.NoError(t, err)
	assert.Empty(t, opts.APIKey)
}

func TestPatchSettingsConnectionSecret(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, integration, updates, want string
		reject                           bool
	}{
		{"clear", "tasks", `{"key":"integrations.tasks.api_key","secret":{"action":"clear"}}`, "", false},
		{"change origin", "tasks", `{"key":"integrations.tasks.endpoint","value":{"string":"https://other.example.com"}}`, "", false},
		{"replace and change origin", "tasks", `{"key":"integrations.tasks.endpoint","value":{"string":"https://other.example.com"}},{"key":"integrations.tasks.api_key","secret":{"action":"set","value":"replacement"}}`, "replacement", false},
		{"blank tasks key", "tasks", `{"key":"integrations.tasks.api_key","secret":{"action":"set","value":"   "}}`, "", true},
		{"blank kata key", "kata", `{"key":"integrations.kata.api_key","secret":{"action":"set","value":"   "}}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			initial := `[integrations.` + tc.integration + `]
endpoint="https://tasks.example.com"
api_key_file="private-path"
api_key_env="EXAMPLE_PRIVATE_NAME"
`
			srv, path := newSettingsTestServer(t, initial)
			get := performSettingsRequest(t, srv, http.MethodGet, settingsPath, nil, "", "")
			require.Equal(t, http.StatusOK, get.Code)
			assert.NotContains(t, get.Body.String(), "private-path")
			assert.NotContains(t, get.Body.String(), "EXAMPLE_PRIVATE_NAME")
			var body SettingsResponse
			require.NoError(t, json.Unmarshal(get.Body.Bytes(), &body))
			assert.Equal(t, &SecretSettingState{Configured: true}, settingsByKey(body.Settings)["integrations."+tc.integration+".api_key"].Secret)
			resp := performSettingsRequest(t, srv, http.MethodPatch, settingsPath, []byte(`{"updates":[`+tc.updates+`]}`), get.Header().Get("ETag"), "")
			if tc.reject {
				require.Equal(t, http.StatusBadRequest, resp.Code, resp.Body.String())
				after, err := os.ReadFile(path)
				require.NoError(t, err)
				assert.Equal(t, initial, string(after), "rejecting a blank replacement must preserve both host selectors")
				return
			}
			require.Equal(t, http.StatusOK, resp.Code, resp.Body.String())
			loaded, err := config.Load(path, t.TempDir())
			require.NoError(t, err)
			assert.Empty(t, loaded.Integrations.Tasks.APIKeyFile)
			assert.Empty(t, loaded.Integrations.Tasks.APIKeyEnv)
			assert.Equal(t, tc.want, loaded.Integrations.Tasks.APIKey)
		})
	}
}
