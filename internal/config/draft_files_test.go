package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDraftFileConfig(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("[drafts]\nattachment_roots = ['"+dir+"']\n"), 0600))
	cfg, err := Load(path, "")
	require.NoError(t, err)
	assert.Equal(t, []string{dir}, cfg.Drafts.AttachmentRoots)
	require.NoError(t, cfg.Save())
	cfg, err = Load(path, "")
	require.NoError(t, err)
	assert.Equal(t, []string{dir}, cfg.Drafts.AttachmentRoots)
	require.NoError(t, os.WriteFile(path, []byte("[drafts]\nattachment_roots = ['relative']\n"), 0600))
	_, err = Load(path, "")
	require.ErrorContains(t, err, "attachment_roots")
}
