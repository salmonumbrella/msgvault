//go:build sqlite_vec

package cmd

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestExportImportersBuiltCLI(t *testing.T) {
	binary := os.Getenv("MSGVAULT_E2E_BINARY")
	if binary == "" {
		t.Skip("set MSGVAULT_E2E_BINARY to the make build binary")
	}
	binary, err := filepath.Abs(binary)
	require.NoError(t, err)

	copyExport := func(fixture string) func(*testing.T) string {
		return func(t *testing.T) string {
			t.Helper()
			dir := t.TempDir()
			require.NoError(t, os.CopyFS(dir, os.DirFS(filepath.Join("../../../internal", fixture))))
			return dir
		}
	}
	for _, tc := range []struct {
		command string
		args    []string
		fixture func(*testing.T) string
	}{
		{"import-messenger", []string{"--me", "test.user@facebook.messenger"}, copyExport("fbmessenger/testdata/json_simple")},
		{"import-gvoice", []string{"--no-default-identity"}, writeGvoiceCLIExport},
		{"import-imazing-csv", []string{"--me", "+15550000001", "--timezone", "UTC"}, writeIMazingCSVCommandFixture},
		{"import-synctech-sms", []string{"--owner-phone", "+15550000001"}, writeSynctechSMSCommandFixture},
		{"import-linkedin", []string{"linkedin", "--me", "https://www.linkedin.com/in/alex-example/"}, copyExport("linkedin/testdata/export")},
		{"import-reddit", []string{"--me", "fictional_owner"}, copyExport("reddit/testdata/export")},
		{"import-x", []string{"--me", "100001"}, func(t *testing.T) string {
			dir := t.TempDir()
			for _, name := range []string{"direct-messages.js", "direct-messages-group.js"} {
				data, err := os.ReadFile(filepath.Join("../../../internal/xarchive/testdata", name))
				require.NoError(t, err)
				testutil.WriteFile(t, dir, name, data)
			}
			return dir
		}},
		{"import-tiktok", []string{"tiktok"}, copyExport("tiktokexport/testdata/json")},
		{"import-whatsapp", []string{"--phone", "+15555550100"}, func(t *testing.T) string {
			path := testutil.NewWhatsAppAppleChatStorage(t)
			testutil.WriteWhatsAppAppleLID(t, filepath.Dir(path))
			return path
		}},
	} {
		t.Run(tc.command, func(t *testing.T) {
			input, err := filepath.Abs(tc.fixture(t))
			require.NoError(t, err)
			info, err := os.Stat(input)
			require.NoError(t, err)
			root := input
			if !info.IsDir() {
				// Include sibling files such as LID.sqlite and any new SQLite sidecars.
				root = filepath.Dir(input)
			}
			before := hashFiles(t, root)
			require.NotEmpty(t, before)

			home, archive, tmp := t.TempDir(), t.TempDir(), t.TempDir()
			args := append([]string{"--home", archive, "--no-log-file", tc.command}, tc.args...)
			args = append(args, input)
			// Run as the daemon's import child so no daemon or listener is needed.
			env := []string{
				"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home,
				"TMPDIR=" + tmp, "TZ=UTC", "NO_COLOR=1",
				daemonCLISubprocessEnv + "=" + strconv.Itoa(os.Getpid()),
			}
			type counts struct {
				Messages, Conversations, Participants, Attachments, Deleted int
			}
			run := func(pass int) counts {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), binary, args...) //nolint:gosec // G702: the test operator supplies the built CLI without a shell.
				cmd.Env = env
				cmd.Dir = home
				output, err := cmd.CombinedOutput()
				require.NoError(t, err, "pass %d\n%s", pass, output)
				require.Equal(t, before, hashFiles(t, root), "source changed on pass %d", pass)

				st, err := store.Open(filepath.Join(archive, "msgvault.db"))
				require.NoError(t, err, "open archive on pass %d", pass)
				defer func() { require.NoError(t, st.Close()) }()
				var got counts
				err = st.DB().QueryRowContext(t.Context(), `
					SELECT COUNT(*),
					       (SELECT COUNT(*) FROM conversations),
					       (SELECT COUNT(*) FROM participants),
					       (SELECT COUNT(*) FROM attachments),
					       COUNT(deleted_from_source_at)
					FROM messages`).Scan(&got.Messages, &got.Conversations, &got.Participants, &got.Attachments, &got.Deleted)
				require.NoError(t, err, "read counts on pass %d", pass)
				require.Positive(t, got.Messages, "pass %d", pass)
				require.Zero(t, got.Deleted, "pass %d", pass)
				return got
			}
			first := run(1)
			require.Equal(t, first, run(2), "archive counts changed on pass 2")
		})
	}
}
