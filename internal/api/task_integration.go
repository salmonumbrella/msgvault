package api

import (
	"context"
	"log/slog"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/taskclient"
)

const (
	taskIntegrationStatusPath = "/api/v1/integrations/tasks/status"
	taskIntegrationTestPath   = "/api/v1/integrations/tasks/test"
)

// TaskIntegrationProbe is the server-side capability boundary. Tests replace
// it with a synthetic probe; production uses taskclient.Evaluate.
type TaskIntegrationProbe func(context.Context, taskclient.IntegrationConfig) taskclient.Status

type TaskIntegrationStatusResponse struct {
	State        taskclient.State `json:"state" enum:"disabled,not_found,authentication_required,unreachable,incompatible,wrong_project,ready" doc:"Current task integration state"`
	Project      string           `json:"project,omitempty" doc:"Configured project when available"`
	Message      string           `json:"message" doc:"Credential-free status explanation"`
	SecurityNote string           `json:"security_note,omitempty" doc:"Platform-specific local socket security limitation"`
}

func registerTaskIntegrationRoutes(api huma.API) {
	registerAPIV1RawHumaJSONRoute[TaskIntegrationStatusResponse](
		api,
		"getTaskIntegrationStatus",
		http.MethodGet,
		"/integrations/tasks/status",
		"Get task integration capability status",
		withServer((*Server).handleTaskIntegrationStatus),
	)
	registerAPIV1RawHumaJSONRoute[TaskIntegrationStatusResponse](
		api,
		"testTaskIntegration",
		http.MethodPost,
		"/integrations/tasks/test",
		"Test task integration discovery, authentication, capabilities, and project",
		withServer((*Server).handleTaskIntegrationStatus),
	)
}

func taskClientConfig(section string, cfg config.TaskIntegrationConfig) (taskclient.IntegrationConfig, error) {
	out := taskclient.IntegrationConfig{Enabled: cfg.Enabled, Endpoint: cfg.Endpoint, DefaultProject: cfg.DefaultProject, TrustPrivateNetwork: cfg.TrustPrivateNetwork}
	if cfg.Enabled {
		key, err := cfg.ResolveAPIKey()
		if err != nil {
			field := "integrations." + section + ".api_key"
			switch {
			case cfg.APIKey == "" && cfg.APIKeyFile != "":
				field += "_file"
			case cfg.APIKey == "" && cfg.APIKeyEnv != "":
				field += "_env"
			}
			slog.Warn("Cannot read task integration API key", "field", field, "error", err)
			return taskclient.IntegrationConfig{}, taskclient.ErrAuthenticationRequired
		}
		out.APIKey = key
	}
	return out, nil
}

func probeTaskIntegration(ctx context.Context, section string, cfg config.TaskIntegrationConfig, probe TaskIntegrationProbe) taskclient.Status {
	opts, err := taskClientConfig(section, cfg)
	if err != nil {
		return taskclient.Status{
			State:   taskclient.StateAuthenticationRequired,
			Project: strings.TrimSpace(cfg.DefaultProject),
			Message: "Cannot read the configured API key.",
		}
	}
	return probe(ctx, opts)
}

func (s *Server) handleTaskIntegrationStatus(w http.ResponseWriter, r *http.Request) {
	cfg := s.cfg.Integrations.Tasks
	status := probeTaskIntegration(r.Context(), "tasks", cfg, s.taskIntegrationProbe)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, TaskIntegrationStatusResponse{
		State:        status.State,
		Project:      status.Project,
		Message:      status.Message,
		SecurityNote: status.SecurityNote,
	})
}
