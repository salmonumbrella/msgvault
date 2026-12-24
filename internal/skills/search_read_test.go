package skills

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderSearchAndRead(t *testing.T) {
	rendered, err := Render("dev")
	require.NoError(t, err)
	i := slices.IndexFunc(rendered, func(s Skill) bool { return s.Name == "msgvault-search" })
	require.NotEqual(t, -1, i)
	search := strings.Join(strings.Fields(rendered[i].Content), " ")
	const window = "after:2025-03-01T00:00:00-08:00 before:2025-04-01T00:00:00-07:00"
	for _, guidance := range []string{
		"midnight UTC", "RFC3339",
		"msgvault search 'from:Lee " + window + "' --account team@example.com --json",
		"msgvault search 'from:lee@example.org " + window + ` "daily trial"' --account team@example.com --json`,
		"--mode=fts", "--mode=vector", "--mode=hybrid", "full-text index coverage",
		"active embeddings index", "embedding endpoint", "only when authorized",
		"index warnings", "sender alias", "use FTS",
		"If authorized to search retained cold conversations, retry with `--mode=fts --include-cold`",
		"in the same account and time window", "Vector and hybrid searches exclude cold conversations",
		"FTS returns a JSON array",
		"`results` array", "omit `source_message_id` and `from_name`",
		"msgvault show-message <id> --json", "source-specific message ID", "generate it locally",
		"`rfc822_message_id`",
		"If the search used `--account`, keep that account without rerunning the search",
		"For an unscoped or collection hit, retry with `--account` for an authorized candidate account",
		"replacing `--collection` if present", "Confirm the same numeric `id`",
		"multiple sources", "exact source unconfirmed",
		"`sent_at` including its UTC offset", "author's own words", "quoted proposal",
	} {
		assert.Contains(t, search, guidance)
	}
}
