package cmd

import (
	"bytes"
	"encoding/json/v2"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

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
	var out bytes.Buffer
	command := newPersonImportCommand()
	command.SetContext(testCtx)
	command.SetOut(&out)
	command.SetArgs([]string{path, "--format", "vcard", "--json"})
	require.NoError(command.Execute())
	var report store.PersonImport
	require.NoError(json.Unmarshal(out.Bytes(), &report))
	assert.Equal(2, report.Counts.Created)
	assert.Equal("contacts.vcf", report.FileName)
}
