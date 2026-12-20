package skills

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRender_SearchMaintenance(t *testing.T) {
	rendered, err := Render("1.2.3")
	require.NoError(t, err)

	const heading = "## Maintain the archive"
	var checklist string
	for _, skill := range rendered {
		if skill.Name != "msgvault-search" {
			assert.NotContains(t, skill.Content, heading, "skill %s", skill.Name)
			continue
		}
		_, rest, found := strings.Cut(skill.Content, heading)
		require.True(t, found)
		checklist, _, _ = strings.Cut(rest, "\n## ")
	}
	require.NotEmpty(t, checklist)
	text := strings.Join(strings.Fields(checklist), " ")
	for _, safeguard := range []string{
		"remote is unavailable, stop", "Never fall back to `--local`",
		"compare API schemas", "stop the daemon and all archive users",
		"full `backup verify`", "empty, isolated directory", "--integrity-check",
		"matching expected and stored schema versions", "doctor fts",
		"revoke access at the provider", "permanently deletes", "Provider messages and earlier backups remain",
	} {
		assert.Contains(t, text, safeguard)
	}
	assert.NotContains(t, checklist, "```")
	assert.NotContains(t, checklist, "msgvault ")
}
