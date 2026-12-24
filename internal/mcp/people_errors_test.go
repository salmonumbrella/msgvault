package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
)

func TestMCPPeopleDaemonErrors(t *testing.T) {
	const building = "the analytics cache may be initializing; try again later, or ask the archive owner to build the cache if it remains unavailable"
	for _, tc := range []struct {
		name, tool, endpoint, engine, readiness, want string
	}{
		{"unknown", ToolGetPersonRelationship, "GET /api/v1/participants/11", "duckdb", "", "observed contact was not found"},
		{"owner", ToolGetPersonRelationship, "POST /api/v1/relationships/11/calendar", "duckdb", "", "no relationship was found for this person"},
		{"calendar", ToolGetPersonRelationship, "POST /api/v1/relationships/11/calendar", "sql-fallback", "building", building},
		{"list", ToolListRelationships, "POST /api/v1/relationships", "sql-fallback", "building", building},
		{"observed", ToolSearchPeople, "POST /api/v1/participants/search", "sql-fallback", "building", building},
		{"profiles", ToolSearchPeople, "POST /api/v1/participants/search", "sql-fallback", "building", building},
		{"postgres", ToolSearchPeople, "POST /api/v1/participants/search", "postgres", "absent", "this tool is not supported on PostgreSQL archives"},
		{"sql", ToolSearchPeople, "POST /api/v1/participants/search", "sql", "absent", `this tool is not supported with analytics engine = "sql"; ask the archive owner to change the engine`},
		{"contact", ToolGetPersonRelationship, "GET /api/v1/participants/11", "initializing", "building", building},
		{"missing", ToolSearchPeople, "POST /api/v1/participants/search", "sql-fallback", "absent", "the analytics cache is unavailable; ask the archive owner to run msgvault build-cache --full-rebuild, then retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("X-Msgvault-Analytics-Engine", tc.engine)
				request := r.Method + " " + r.URL.Path
				switch {
				case request == tc.endpoint:
					// Return the daemon error below.
				case tc.tool == ToolSearchPeople && request == "GET /api/v1/people":
					if tc.name == "profiles" {
						_, _ = fmt.Fprint(w, `{"people":[{"id":7,"display_name":"Example"}]}`)
					} else {
						_, _ = fmt.Fprint(w, `{"people":[]}`)
					}
					return
				case tc.tool == ToolGetPersonRelationship && request == "GET /api/v1/participants/11":
					_, _ = fmt.Fprint(w, `{"id":11,"activity_count":1}`)
					return
				default:
					assert.Fail(t, "unexpected daemon request", "%s", request)
					http.NotFound(w, r)
					return
				}
				if tc.readiness == "" {
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"error":"participant_not_found","message":"Participant cluster not found"}`)
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = fmt.Fprintf(w, `{"error":"analytical_cache_unavailable","message":"private detail","readiness":%q}`, tc.readiness)
			}))
			t.Cleanup(daemon.Close)
			engine, err := daemonclient.NewEngine(daemonclient.Config{URL: daemon.URL, AllowInsecure: true})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, engine.Close()) })
			args := map[string]any{}
			if tc.tool == ToolGetPersonRelationship {
				args["participant_id"] = 11
			}
			result := rawCallTool(t, peopleToolOptions(daemonclient.NewPeopleBrowser(engine)), tc.tool, args)
			assert.Equal(t, true, result["isError"])
			assert.Equal(t, tc.want, toolErrorTextFromResult(t, result))
		})
	}
}
