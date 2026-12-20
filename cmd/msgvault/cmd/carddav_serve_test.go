package cmd

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
)

func TestCardDAVServeCLI(t *testing.T) {
	password := rand.Text()
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/carddav/serve/devices":
			assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"device_id": "reader", "password": password}))
		case "GET /api/v1/carddav/serve/devices":
			_, _ = w.Write([]byte(`{"devices":["reader"],"pending_review_person_ids":[11]}`))
		case "GET /api/v1/carddav/serve/people/11/preview":
			_, _ = w.Write([]byte(`{"vcard":"BEGIN:VCARD","approval_token":"review"}`))
		default:
			if r.Method == http.MethodPost {
				var body map[string]string
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				if strings.HasSuffix(r.URL.Path, "/revoke") {
					if body["device_id"] == "reader " {
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"error":"not_found","message":"Device not found"}`))
						return
					}
					assert.Equal(t, "reader", body["device_id"])
				} else {
					assert.Equal(t, "review", body["approval_token"])
				}
			}
			_, _ = w.Write([]byte(`{"status":"ok","message":"done"}`))
		}
	}))
	t.Cleanup(server.Close)
	home := t.TempDir()
	ctx := withStoreResolverConfig(t, &config.Config{HomeDir: home, Data: config.DataConfig{DataDir: home}, Remote: config.RemoteConfig{URL: server.URL, AllowInsecure: true}})
	for _, args := range [][]string{{"issue"}, {"list"}, {"enable", "11", "--preview"}, {"enable", "11", "--approve", "review"}, {"disable", "11"}, {"revoke", "reader"}, {"enable", "11", "--preview", "--approve", "review"}, {"disable", "0"}, {"enable", "11", "--approve", ""}, {"enable", "11", "--preview", "--approve", ""}, {"revoke", "reader "}} {
		cmd := newCardDAVCmd()
		cmd.SetContext(ctx)
		cmd.SetArgs(append([]string{"serve"}, args...))
		out := &bytes.Buffer{}
		cmd.SetOut(out)
		cmd.SetErr(out)
		err := cmd.Execute()
		if args[0] == "list" {
			assert.Contains(t, out.String(), "pending_review_person_ids")
		}
		if slices.Contains(args, "reader ") {
			require.ErrorContains(t, err, "Device not found")
			continue
		}
		if slices.Contains(args, "") || len(args) == 5 || slices.Contains(args, "0") {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		if args[0] == "issue" {
			assert.Contains(t, out.String(), password)
		}
		if slices.Contains(args, "--preview") {
			assert.Contains(t, out.String(), "review")
		}
	}
	assert.Equal(t, []string{"POST /api/v1/carddav/serve/devices", "GET /api/v1/carddav/serve/devices", "GET /api/v1/carddav/serve/people/11/preview", "POST /api/v1/carddav/serve/people/11", "DELETE /api/v1/carddav/serve/people/11", "POST /api/v1/carddav/serve/devices/revoke", "POST /api/v1/carddav/serve/devices/revoke"}, requests)
}
