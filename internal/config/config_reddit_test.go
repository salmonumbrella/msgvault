package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/fileutil"
)

func TestRedditClientSecret(t *testing.T) {
	t.Run("default environment", func(t *testing.T) {
		t.Setenv("MSGVAULT_REDDIT_CLIENT_SECRET", " from-default \n")
		token, err := loadConfigText(t, "[reddit]\n").RedditClientSecret()
		require.NoError(t, err)
		assert.Equal(t, "from-default", token)
	})
	t.Run("named environment", func(t *testing.T) {
		t.Setenv("MSGVAULT_REDDIT_CLIENT_SECRET", "ignored")
		t.Setenv("EXAMPLE_REDDIT_SECRET", "from-named")
		token, err := loadConfigText(t, "[reddit]\nclient_secret_env = \"EXAMPLE_REDDIT_SECRET\"\n").RedditClientSecret()
		require.NoError(t, err)
		assert.Equal(t, "from-named", token)
	})
	t.Run("file relative to config", func(t *testing.T) {
		t.Setenv("MSGVAULT_REDDIT_CLIENT_SECRET", "ignored")
		dir := t.TempDir()
		require.NoError(t, fileutil.SecureWriteFile(filepath.Join(dir, "reddit-secret"), []byte("from-file\n"), 0o600))
		path := filepath.Join(dir, "config.toml")
		require.NoError(t, os.WriteFile(path, []byte("[reddit]\nclient_secret_file = \"reddit-secret\"\n"), 0o600))
		cfg, err := Load(path, "")
		require.NoError(t, err)
		token, err := cfg.RedditClientSecret()
		require.NoError(t, err)
		assert.Equal(t, "from-file", token)
	})
	t.Run("missing", func(t *testing.T) {
		t.Setenv("MSGVAULT_REDDIT_CLIENT_SECRET", "")
		_, err := loadConfigText(t, "").RedditClientSecret()
		require.ErrorContains(t, err, "MSGVAULT_REDDIT_CLIENT_SECRET")
	})
	t.Run("invalid", func(t *testing.T) {
		require.ErrorContains(t, loadConfigTextError(t, "[reddit]\nclient_secret_env = \"X\"\nclient_secret_file = \"token\"\n"), "not both")
		require.ErrorContains(t, loadConfigTextError(t, "[reddit]\nclient_secret_env = \"not a name\"\n"), "reddit.client_secret_env")
	})
}
