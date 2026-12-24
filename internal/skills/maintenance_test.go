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

	var checklist string
	for _, skill := range rendered {
		if skill.Name != "msgvault-search" {
			continue
		}
		_, description := parseFrontmatter(t, skill.Content)
		assert.Contains(t, description, "archive maintenance")
		_, rest, found := strings.Cut(skill.Content, "## Maintain the archive")
		require.True(t, found)
		checklist, _, _ = strings.Cut(rest, "\n## ")
	}
	require.NotEmpty(t, checklist)
	text := strings.Join(strings.Fields(checklist), " ")
	for _, safeguard := range []string{
		"require explicit owner approval", "remote is unavailable, stop", "Never fall back to `--local`",
		"`backup init --repo REPO`", "Pause API readers", "`backup create --repo REPO`", "Stop if capture fails",
		"`backup verify ID --repo REPO`", "`backup restore ID --repo REPO --target DIR --integrity-check`",
		"`database_url`, `data_dir` and `[remote] url`", "stop the daemon and all archive users",
		"`schema-version --database`", "`migrate`", "`doctor fts --json`", "`next_cursor`", "`--cursor`",
		"`rebuild-fts` only for SQLite", "revoke access at the provider", "permanently deletes",
		"`remove-account --source-id ID --dry-run` without `--json`", "Require exit status zero",
	} {
		assert.Contains(t, text, safeguard)
	}
}
