package cmd

import (
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestPersonImportCLIProductionAdapter(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	st := testutil.NewTestStore(t)
	serverCfg := &config.Config{Server: config.ServerConfig{APIKey: "test-key"}}
	srv := api.NewServerWithOptions(api.ServerOptions{Config: serverCfg, Store: &storeAPIAdapter{store: st}, Logger: slog.New(slog.DiscardHandler)})
	httpServer := httptest.NewServer(srv.Router())
	t.Cleanup(httpServer.Close)
	home := t.TempDir()
	testCtx := withStoreResolverConfig(t, &config.Config{HomeDir: home, Data: config.DataConfig{DataDir: home}, Remote: config.RemoteConfig{URL: httpServer.URL, APIKey: "test-key", AllowInsecure: true}})

	path := filepath.Join(home, "contacts.vcf")
	require.NoError(os.WriteFile(path, []byte("BEGIN:VCARD\nVERSION:3.0\nFN:Ada\nEND:VCARD\nBEGIN:VCARD\nVERSION:3.0\nFN:Ben\nEND:VCARD\n"), 0600))
	for _, tc := range []struct {
		answer  string
		flags   []string
		status  string
		imports int
	}{
		{"no\n", nil, "Nothing saved", 0},
		{"", nil, "closed", 0},
		{"", []string{"--json"}, "preview", 0},
		{"Yes\n", nil, "complete", 1},
		{"", []string{"--yes"}, "complete", 2},
		{"", []string{"--yes", "--json"}, "complete", 3},
	} {
		var out bytes.Buffer
		command := newPersonImportCommand()
		command.SetContext(testCtx)
		command.SetOut(&out)
		command.SetErr(&out)
		command.SetIn(strings.NewReader(tc.answer))
		command.SetArgs(append([]string{path, "--format", "vcard"}, tc.flags...))
		err := command.Execute()
		if tc.status == "closed" {
			require.ErrorContains(err, "--yes")
		} else {
			require.NoError(err)
			assert.Contains(out.String(), tc.status)
			if len(tc.flags) > 0 && tc.flags[len(tc.flags)-1] == "--json" {
				var report store.PersonImport
				require.NoError(json.Unmarshal(out.Bytes(), &report))
				assert.Equal(tc.status, report.Status)
				assert.Equal("contacts.vcf", report.FileName)
			} else {
				assert.Contains(out.String(), "Preview (nothing saved)")
			}
		}
		list, err := st.ListPersonImportsContext(t.Context())
		require.NoError(err)
		assert.Len(list, tc.imports)
	}
}

func TestPersonImportOlderDaemon(t *testing.T) {
	var previews, saves atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/health" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","api_schema_version":"9.0.0"}`))
			return
		}
		if r.URL.Query().Get("dry_run") == "true" {
			previews.Add(1)
		} else {
			saves.Add(1)
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(server.Close)
	ctx := withStoreResolverConfig(t, &config.Config{Remote: config.RemoteConfig{URL: server.URL, AllowInsecure: true}})
	remoteAPISchemaCheckEnabled = true
	t.Cleanup(func() { remoteAPISchemaCheckEnabled = false })
	path := filepath.Join(t.TempDir(), "contacts.csv")
	require.NoError(t, os.WriteFile(path, []byte("Name\nAda\n"), 0600))
	command := newPersonImportCommand()
	command.SetContext(ctx)
	command.SetArgs([]string{path, "--format", "google-csv", "--yes"})
	err := command.Execute()
	require.ErrorContains(t, err, "server can't import contact files yet")
	require.ErrorContains(t, err, "Update the daemon")
	assert.Equal(t, int32(1), previews.Load())
	assert.Zero(t, saves.Load())
}

func TestPersonImportReport(t *testing.T) {
	var out bytes.Buffer
	command := &cobra.Command{}
	command.SetOut(&out)
	report := &store.PersonImport{Status: "preview", Counts: store.PersonImportCounts{Review: 1, Skipped: 1}, Entries: []store.PersonImportEntry{{Ordinal: 1, Outcome: "skipped", Error: "unreadable"}, {Ordinal: 2, Name: "Ada", Outcome: "review"}}}
	require.NoError(t, writePersonImport(command, report))
	assert.Contains(t, out.String(), `#1: skipped ("unreadable")`)
	assert.Contains(t, out.String(), `#2 "Ada": review`)
	assert.Contains(t, out.String(), "can create separate profiles")
	out.Reset()
	report.Status = "complete"
	require.NoError(t, writePersonImport(command, report))
	assert.Contains(t, out.String(), "msgvault identity matches list")
}
