package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMSMailDraftConfig(t *testing.T) {
	assertions := assert.New(t)
	requirements := require.New(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "[[msmail.drafts]]\nsource_id = 42\nenabled = true\n"
	requirements.NoError(os.WriteFile(path, []byte(content), 0o600))
	cfg, err := Load(path, "")
	requirements.NoError(err)
	requirements.Len(cfg.MSMail.Drafts, 1)
	assertions.Equal(int64(42), cfg.MSMail.Drafts[0].SourceID)
	assertions.True(cfg.MSMail.Drafts[0].Enabled)

	for _, invalid := range []string{
		"[[msmail.drafts]]\nenabled = true\n",
		"[[msmail.drafts]]\nsource_id = 0\nenabled = true\n",
		"[[msmail.drafts]]\nsource_id = 42\nenabled = true\n[[msmail.drafts]]\nsource_id = 42\nenabled = false\n",
		"[[msmail.drafts]]\nsource_id = 42\nenabled = true\nextra = true\n",
	} {
		requirements.NoError(os.WriteFile(path, []byte(invalid), 0o600))
		_, err := Load(path, "")
		requirements.Error(err)
	}
}
