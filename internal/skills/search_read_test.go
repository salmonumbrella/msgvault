package skills

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderSearchAndRead(t *testing.T) {
	rendered, err := Render("dev")
	require.NoError(t, err)

	var search string
	for _, skill := range rendered {
		if skill.Name == "msgvault-search" {
			search = skill.Content
			break
		}
	}
	require.NotEmpty(t, search)
	for _, guidance := range []string{
		`msgvault search 'from:Lee after:2025-03-01 before:2025-04-01' --account team@example.com --json`,
		`msgvault search 'from:lee@example.org after:2025-03-01 before:2025-04-01 "daily trial"' --account team@example.com --json`,
		"--mode=fts", "--mode=vector", "--mode=hybrid",
		"index warnings on stderr", "sender alias",
		"scoped account, sender, `id`, `source_message_id`",
		"`sent_at` including its UTC offset or `Z`",
		"author's own words", "quoted proposal",
	} {
		assert.Contains(t, search, guidance)
	}
}
