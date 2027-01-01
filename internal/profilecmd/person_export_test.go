package profilecmd

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPersonExport(t *testing.T) {
	t.Parallel()
	const card = "BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Alex Example\r\nEND:VCARD\r\n"
	for _, tc := range []struct {
		name, ids string
		args      []string
	}{
		{"stdout", "8,7", []string{"--id", "8", "--id", "7"}},
		{"file", "", []string{"--all"}},
		{"empty output", "", []string{"--all", "--output", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodGet, r.Method)
				assert.Equal(t, "/api/v1/people/vcards", r.URL.Path)
				assert.Equal(t, tc.ids != "", r.URL.Query().Has("ids"))
				assert.Equal(t, tc.ids, r.URL.Query().Get("ids"))
				w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
				w.Header().Set("X-Msgvault-Cards-Written", "1")
				w.Header().Set("X-Msgvault-Details-Omitted", "2")
				w.Header().Set("X-Msgvault-People-Skipped", "1")
				_, err := w.Write([]byte(card))
				assert.NoError(t, err)
			}))
			t.Cleanup(srv.Close)
			cmd := testRuntime(srv.URL).Export()
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			file := filepath.Join(t.TempDir(), "people.vcf")
			args := tc.args
			if tc.name == "file" {
				args = append(args, "--output", file)
			}
			cmd.SetArgs(args)
			if tc.name == "empty output" {
				cmd.SilenceUsage = true
				require.Error(t, cmd.ExecuteContext(t.Context()))
				assert.Empty(t, stdout.String())
				return
			}
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			assert.Equal(t, "1 card written, 2 details left out, 1 person skipped.\n", stderr.String())
			if tc.name == "file" {
				assert.Empty(t, stdout.String())
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				assert.Equal(t, card, string(data))
			} else {
				assert.Equal(t, card, stdout.String())
			}
		})
	}
}

func TestPersonExportNoCards(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/vcard; charset=utf-8")
		w.Header().Set("X-Msgvault-Cards-Written", "0")
		w.Header().Set("X-Msgvault-Details-Omitted", "1")
		w.Header().Set("X-Msgvault-People-Skipped", "1")
	}))
	t.Cleanup(srv.Close)
	for _, target := range []string{"stdout", "new", "existing"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			cmd := testRuntime(srv.URL).Export()
			var stdout, stderr bytes.Buffer
			cmd.SetOut(&stdout)
			cmd.SetErr(&stderr)
			file := filepath.Join(t.TempDir(), "people.vcf")
			if target == "existing" {
				require.NoError(t, os.WriteFile(file, []byte("previous export"), 0600))
			}
			args := []string{"--all"}
			want := "0 cards written, 1 detail left out, 1 person skipped.\n"
			if target != "stdout" {
				args = append(args, "--output", file)
				want += "No file was saved.\n"
			}
			cmd.SetArgs(args)
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			assert.Empty(t, stdout.String())
			assert.Equal(t, want, stderr.String())
			if target == "existing" {
				data, err := os.ReadFile(file)
				require.NoError(t, err)
				assert.Equal(t, "previous export", string(data))
			} else {
				assert.NoFileExists(t, file)
			}
		})
	}
}

func TestPersonExportRequiresSelection(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{}, {"--all", "--id", "1"}, {"--id", "0"}, {"--id", ""}, {"--all=false"}} {
		runtime := testRuntime("")
		runtime.Open = nil
		cmd := runtime.Export()
		cmd.SetArgs(args)
		cmd.SilenceErrors = true
		require.Error(t, cmd.ExecuteContext(t.Context()), args)
	}
}

func TestPersonExportServerSelectionError(t *testing.T) {
	t.Parallel()
	const message = "Expected one list of up to 500 distinct positive person IDs"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "1,1", r.URL.Query().Get("ids"))
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.Write([]byte(`{"error":"invalid_ids","message":"` + message + `"}`))
		assert.NoError(t, err)
	}))
	t.Cleanup(srv.Close)
	cmd := testRuntime(srv.URL).Export()
	cmd.SetArgs([]string{"--id", "1", "--id", "1"})
	cmd.SilenceErrors = true
	require.ErrorContains(t, cmd.ExecuteContext(t.Context()), message)
}
