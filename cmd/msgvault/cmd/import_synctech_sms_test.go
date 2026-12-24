package cmd

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestImportSynctechSMSRequiresOwnerPhone(t *testing.T) {
	dir := t.TempDir()
	cfg := config.NewDefaultConfig()
	testCtx := testInvocationContext(t.Context(), cfg, invocationOptions{})
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	cmd := newTestRootCmd()
	cmd.SetContext(testCtx)
	cmd.AddCommand(newImportSynctechSMSCmd())
	cmd.SetArgs([]string{"import-synctech-sms", dir})
	err := cmd.Execute()
	require.Error(t, err)
	require.ErrorContains(t, err, "--owner-phone is required")
}

func TestImportSynctechSMSCommandRuns(t *testing.T) {
	markDaemonCLISubprocessForTest(t)

	home := t.TempDir()
	input := writeSynctechSMSCommandFixture(t)
	cfg := config.NewDefaultConfig()
	testCtx := testInvocationContext(t.Context(), cfg, invocationOptions{})
	cfg.HomeDir = home
	cfg.Data.DataDir = home
	cmd := newTestRootCmd()
	cmd.SetContext(testCtx)
	cmd.AddCommand(newImportSynctechSMSCmd())
	cmd.SetArgs([]string{"import-synctech-sms", "--owner-phone", "+15550000001", input})
	require.NoError(t, cmd.Execute(), "Execute")
	st, err := store.OpenForTest(t.Context(), cfg.DatabaseDSN())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, st.Close()) })
	var messages int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM messages`).Scan(&messages))
	require.Positive(t, messages)
}

func writeSynctechSMSCommandFixture(t *testing.T) string {
	t.Helper()
	return testutil.WriteFile(t, t.TempDir(), "sms.xml", []byte(`<smses count="1"><sms address="+15551234567" date="1717214400000" type="1" body="hello" read="1" status="-1"/></smses>`))
}

func TestImportSynctechSMSNoBackup(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	input := filepath.Join(t.TempDir(), "other.xml")
	require.NoError(t, os.WriteFile(input, []byte("<other/>"), 0600))
	for _, path := range []string{input, t.TempDir()} {
		cfg := config.NewDefaultConfig()
		cfg.HomeDir = t.TempDir()
		cfg.Data.DataDir = cfg.HomeDir
		cmd := newTestRootCmd()
		cmd.SetContext(testInvocationContext(t.Context(), cfg, invocationOptions{}))
		cmd.AddCommand(newImportSynctechSMSCmd())
		cmd.SetArgs([]string{"import-synctech-sms", "--owner-phone", "+15550000001", path})
		require.ErrorContains(t, cmd.Execute(), "no SMS Backup & Restore backup found in "+path)
	}
}
