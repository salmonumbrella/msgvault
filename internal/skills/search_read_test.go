package skills

import (
	"strings"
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
	search = strings.Join(strings.Fields(search), " ")
	for _, guidance := range []string{
		`msgvault search 'from:Lee after:2025-03-01 before:2025-04-01' --account team@example.com --json`,
		`msgvault search 'from:lee@example.org after:2025-03-01 before:2025-04-01 "daily trial"' --account team@example.com --json`,
		"--mode=fts", "--mode=vector", "--mode=hybrid",
		"Body matches depend on full-text index coverage",
		"Both require free text and a usable active embeddings index on the selected daemon",
		"The daemon sends query text to its configured embedding endpoint. Use it only when authorized.",
		"index warnings on stderr", "sender alias",
		"If embeddings are unavailable, report that gap and use FTS",
		"FTS returns a JSON array",
		"Vector and hybrid searches return a JSON object with a `results` array",
		"Those hits omit `source_message_id` and `from_name`",
		"Use the hit's `id` with `msgvault show-message <id> --json` to get the provider ID (`source_message_id`)",
		"scoped account, sender, `id`, `source_message_id`",
		"`sent_at` including its UTC offset or `Z`",
		"author's own words", "quoted proposal",
	} {
		assert.Contains(t, search, guidance)
	}
}
