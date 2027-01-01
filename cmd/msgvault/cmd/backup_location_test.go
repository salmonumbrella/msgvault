package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
)

func TestBackupCreateLocalRepo(t *testing.T) {
	const unset = "<unset>"
	chosen := t.TempDir()
	for _, tc := range []struct {
		name, config, env, flag, want string
	}{
		{"daemon default", "", unset, "", ""},
		{"configured", "configured", unset, "", ""},
		{"flag only", "configured", unset, "explicit", "explicit"},
		{"environment", "configured", chosen, "", chosen},
		{"explicit", "configured", "chosen", "explicit", "explicit"},
		{"relative", "configured", "relative", "", "relative"},
		{"cleared", "configured", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			cfg := fmt.Sprintf("[backup]\nrepo = %q\n", tc.config)
			require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0o600))
			t.Setenv("MSGVAULT_BACKUP_REPO", tc.env)
			if tc.env == unset {
				require.NoError(t, os.Unsetenv("MSGVAULT_BACKUP_REPO"))
			}
			cwd, err := os.Getwd()
			require.NoError(t, err)
			server, requests := newDaemonCLIRunnerTestServer(t, func(req daemonCLIRunTestRequest) {
				if tc.want == "" {
					assert.NotContains(t, strings.Join(req.Args, " "), "--repo")
				} else {
					assert.Contains(t, req.Args, "--repo="+tc.want)
				}
				assert.Equal(t, cwd, req.Cwd)
			})
			writeStatsHTTPDaemonRuntime(t, home, server)
			args := []string{"--home", home, "backup", "create"}
			if tc.flag != "" {
				args = append(args, "--repo", tc.flag)
			}
			err = executeRootForTest(t.Context(), nil, io.Discard, io.Discard, args...)
			if tc.env == "" {
				require.ErrorContains(t, err, "no repository configured")
				assert.Zero(t, requests.Load())
				return
			}
			require.NoError(t, err)
			assert.EqualValues(t, 1, requests.Load())
		})
	}
}

func backupRemoteHome(t *testing.T, url string) string {
	t.Helper()
	home := t.TempDir()
	cfg := fmt.Sprintf("[remote]\nurl = %q\nallow_insecure = true\n[backup]\nrepo = 'configured'\n", url)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0o600))
	t.Setenv("MSGVAULT_BACKUP_REPO", filepath.Join(home, "chosen"))
	return home
}

func TestBackupCreateRemoteLocation(t *testing.T) {
	for _, failure := range []string{"child", "refused", "offline"} {
		t.Run(failure, func(t *testing.T) {
			check := func(req daemonCLIRunTestRequest) {
				assert.NotContains(t, strings.Join(req.Args, " "), "--repo")
			}
			var server *httptest.Server
			if failure == "refused" {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req daemonCLIRunTestRequest
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&req))
					check(req)
					http.Error(w, "backup refused", http.StatusForbidden)
				}))
				t.Cleanup(server.Close)
			} else {
				server, _ = newDaemonCLIRunnerTestServer(t, check,
					`{"type":"stderr","data":"Error: missing repository\n"}`,
					`{"type":"error","error":"msgvault: cli subprocess exited non-zero"}`)
				if failure == "offline" {
					server.Close()
				}
			}
			home := backupRemoteHome(t, server.URL)
			silence := backupCreateCmd.SilenceErrors
			t.Cleanup(func() { backupCreateCmd.SilenceErrors = silence })
			var stderr bytes.Buffer
			err := executeRootForTest(t.Context(), nil, io.Discard, &stderr, "--home", home, "backup", "create")
			require.Error(t, err)
			assert.Contains(t, stderr.String(), "Using the remote server "+server.URL)
			assert.Equal(t, 1, strings.Count(stderr.String(), "Error:"), stderr.String())
			if failure == "child" {
				require.ErrorIs(t, err, errCLISubprocessProxied)
				assert.Contains(t, stderr.String(), "missing repository")
			}
		})
	}
}

func TestBackupLocalLocation(t *testing.T) {
	server, requests := newDaemonCLIRunnerTestServer(t, nil)
	for _, local := range []bool{false, true} {
		home := backupRemoteHome(t, server.URL)
		for _, sub := range []string{"init", "list", "verify", "restore"} {
			var stdout, stderr bytes.Buffer
			missing := sub == "verify" || sub == "restore"
			args := []string{"--home", home, fmt.Sprintf("--local=%t", local), "backup", sub}
			if missing {
				args = append(args, "--repo", filepath.Join(home, "missing"))
			}
			if sub == "restore" {
				args = append(args, "--target", t.TempDir())
			}
			err := executeRootForTest(t.Context(), nil, &stdout, &stderr, args...)
			if missing {
				require.ErrorContains(t, err, "opening backup repository")
			} else {
				require.NoError(t, err)
			}
			assert.NotContains(t, stdout.String(), "this machine")
			assert.Equal(t, !local, strings.Contains(stderr.String(), "this machine"), sub)
		}
	}
	assert.Zero(t, requests.Load())
}

func TestBackupRepoBuiltCLI(t *testing.T) {
	binary := os.Getenv("MSGVAULT_E2E_BINARY")
	if binary == "" {
		t.Skip("set MSGVAULT_E2E_BINARY to the built CLI")
	}
	home := t.TempDir()
	configured, chosen := t.TempDir(), t.TempDir()
	cfg := fmt.Sprintf("[server]\napi_port = 0\n[backup]\nrepo = %q\n", configured)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.toml"), []byte(cfg), 0o600))
	run := func(ctx context.Context, repo string, args ...string) {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, append([]string{"--home", home}, args...)...) //nolint:gosec // The test operator supplies the built CLI.
		cmd.Env = []string{"HOME=" + home, "USERPROFILE=" + home, "PATH=" + os.Getenv("PATH")}
		if repo != "" {
			cmd.Env = append(cmd.Env, "MSGVAULT_BACKUP_REPO="+repo)
		}
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, "%v: %s", args, out)
	}
	t.Cleanup(func() {
		// The test context is canceled before cleanup.
		run(context.WithoutCancel(t.Context()), "", "daemon", "stop")
	})
	run(t.Context(), "", "backup", "init")
	run(t.Context(), chosen, "backup", "init")
	checkSnapshots := func(path string, want int) {
		t.Helper()
		repo, err := backup.Open(path)
		require.NoError(t, err)
		snapshots, err := repo.ListSnapshots()
		require.NoError(t, err)
		assert.Len(t, snapshots, want, path)
	}
	run(t.Context(), "", "daemon", "start")
	run(t.Context(), chosen, "backup", "create")
	checkSnapshots(configured, 0)
	checkSnapshots(chosen, 1)

	run(t.Context(), "", "daemon", "stop")
	run(t.Context(), chosen, "backup", "create")
	checkSnapshots(chosen, 2)
	run(t.Context(), "", "backup", "create")
	checkSnapshots(configured, 1)
	checkSnapshots(chosen, 2)
}
