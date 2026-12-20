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
		"Only read-only examples may run autonomously", "require explicit owner approval",
		"remote is unavailable, stop", "Never fall back to `--local`", "compare API schemas",
		"pause API readers before capture", "Omit `--json` for `backup verify` and both `schema-version` checks",
		"verification and restore run locally", "capture repository", "captured snapshot ID for both",
		"full `backup verify ID --repo REPO`", "`backup restore ID --repo REPO --target DIR --integrity-check`",
		"PostgreSQL into an isolated database", "`database_url`, `data_dir` and `[remote] url`",
		"server, database and attachment store all target the rehearsal copy",
		"stop the daemon and all archive users", "`schema-version --database`", "Run `migrate`", "After partial migration",
		"doctor fts --json", "without checking index integrity", "`incomplete` and a nonzero exit",
		"`next_cursor` to `--cursor`", "retain findings from every page", "`incomplete` alone never justifies a rebuild",
		"`rebuild-fts` only for SQLite", "attempts to revoke an unshared Gmail grant at Google",
		"revoke access at the provider", "log out Matrix or Telegram", "permanently deletes",
	} {
		assert.Contains(t, text, safeguard)
	}
}
