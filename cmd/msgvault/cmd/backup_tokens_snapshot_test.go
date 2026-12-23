package cmd

import (
	"bytes"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/telegramsync"
	"go.kenn.io/msgvault/internal/testutil"
)

func prepareBackupTokenRestore(t *testing.T) {
	t.Helper()
	oldOut, oldErr, oldLogger := rootCmd.OutOrStdout(), rootCmd.ErrOrStderr(), slog.Default()
	t.Cleanup(func() {
		resetBackupRestoreFlags()
		rootCmd.SetOut(oldOut)
		rootCmd.SetErr(oldErr)
		rootCmd.SetArgs(nil)
		slog.SetDefault(oldLogger)
	})
}

func backupTokenFixture(t *testing.T) (*config.Config, string, string) {
	t.Helper()
	require := require.New(t)
	dataDir := t.TempDir()
	cfg := &config.Config{HomeDir: t.TempDir()}
	cfg.Data.DataDir = dataDir
	dbPath := filepath.Join(dataDir, "msgvault.db")
	st := testutil.NewSQLiteTestStoreAt(t, dbPath)
	require.NoError(st.Close())
	attachments := filepath.Join(dataDir, "attachments")
	require.NoError(os.MkdirAll(attachments, 0o700))

	return cfg, dbPath, attachments
}

func createBackupTokenSnapshot(t *testing.T, cfg *config.Config, dbPath, attachments string) *backup.Repo {
	t.Helper()
	return createSelectedTokenSnapshot(t, cfg, dbPath, attachments, selectBackupTokens(t, cfg))
}

func selectBackupTokens(t *testing.T, cfg *config.Config) backup.ExtrasSpec {
	t.Helper()
	oldInclude, oldConfig, oldPlain := backupCreateIncludeTokens, backupCreateIncludeConfig, backupCreateAllowPlaintextSecrets
	backupCreateIncludeTokens, backupCreateIncludeConfig, backupCreateAllowPlaintextSecrets = true, false, true
	t.Cleanup(func() {
		backupCreateIncludeTokens, backupCreateIncludeConfig, backupCreateAllowPlaintextSecrets = oldInclude, oldConfig, oldPlain
	})
	extras, err := backupExtrasSpec(cfg)
	require.NoError(t, err)
	return extras
}

func createSelectedTokenSnapshot(t *testing.T, cfg *config.Config, dbPath, attachments string, extras backup.ExtrasSpec) *backup.Repo {
	t.Helper()
	require := require.New(t)
	repo, err := backup.Init(filepath.Join(t.TempDir(), "repo"))
	require.NoError(err)
	_, err = backup.Create(t.Context(), repo, backupapp.New("test"), backup.CreateOptions{
		DBPath: dbPath, ContentDir: attachments, DataDir: cfg.Data.DataDir,
		Extras: extras, IncludeTokens: true, AllowPlaintextSecrets: true,
	})
	require.NoError(err)
	return repo
}

func runBackupTokenRestore(t *testing.T, cfg *config.Config, repo *backup.Repo, args ...string) (string, error) {
	t.Helper()
	resetBackupRestoreFlags()
	var output bytes.Buffer
	rootCmd.SetOut(&output)
	rootCmd.SetErr(io.Discard)
	rootCmd.SetArgs(append([]string{"--home", cfg.HomeDir, "--no-log-file", "backup", "restore", "--repo", repo.Root()}, args...))
	err := executeRootContext(t.Context(), rootCmd)
	return output.String(), err
}

func TestBackupSkipsTelegramSessions(t *testing.T) {
	cfg, dbPath, attachments := backupTokenFixture(t)
	tokens := filepath.Join(cfg.Data.DataDir, "tokens")
	creds := telegramsync.Credentials{UserID: 123, APIID: 1, APIHash: "test", Session: []byte("session")}
	require.NoError(t, telegramsync.SaveCredentials(tokens, creds))
	require.NoError(t, telegramsync.SavePendingCredentials(tokens, creds))
	sessions, err := os.ReadDir(tokens)
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	var skip []string
	for _, session := range sessions {
		staged := "." + session.Name() + ".tmp-12345"
		require.NoError(t, os.WriteFile(filepath.Join(tokens, staged), []byte("session"), 0o600))
		skip = append(skip, "tokens/"+session.Name(), "tokens/"+staged)
	}
	keep := []string{
		"tokens/provider/" + sessions[0].Name(),
		"tokens/telegram_alerts@example.com.json", "tokens/.pending_telegram_alerts@example.com.json.tmp-12345",
		"tokens/telegram_123.json", "tokens/matrix_123.json", "tokens/telegram_123.lock",
		"tokens/.matrix_123.json.tmp-12345", "tokens/carddav-connections/work/carddav.json", "client_secret.json",
	}
	for _, rel := range keep {
		path := filepath.Join(cfg.Data.DataDir, rel)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte(rel), 0o600))
	}
	repo := createBackupTokenSnapshot(t, cfg, dbPath, attachments)
	prepareBackupTokenRestore(t)
	target := filepath.Join(t.TempDir(), "restored")
	_, err = runBackupTokenRestore(t, cfg, repo, "--target", target)
	require.NoError(t, err)
	for _, rel := range keep {
		got, err := os.ReadFile(filepath.Join(target, rel))
		require.NoError(t, err)
		require.Equal(t, rel, string(got))
	}
	for _, rel := range skip {
		require.NoFileExists(t, filepath.Join(target, rel))
	}
}

func TestBackupSkipsTokenDeletedAfterSelection(t *testing.T) {
	cfg, dbPath, attachments := backupTokenFixture(t)
	require.NoError(t, os.MkdirAll(cfg.TokensDir(), 0o700))
	removed := filepath.Join(cfg.TokensDir(), "removed.json")
	require.NoError(t, os.WriteFile(removed, []byte("token"), 0o600))
	extras := selectBackupTokens(t, cfg)
	require.NoError(t, os.Remove(removed))
	createSelectedTokenSnapshot(t, cfg, dbPath, attachments, extras)
}
