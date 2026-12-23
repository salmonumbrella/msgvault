package cmd

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestSubredditCommandsEmptyAndMissingConfig(t *testing.T) {
	markDaemonCLISubprocessForTest(t)
	home := t.TempDir()
	out, err := runRootForTest(t, home, "source", "reddit", "list")
	require.NoError(t, err)
	assert.Contains(t, out, "No subreddits followed.")
	_, err = runRootForTest(t, home, "source", "reddit", "add", "r/examplesub")
	require.ErrorContains(t, err, "[reddit] client_id, contact")
}
