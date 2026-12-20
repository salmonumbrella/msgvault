package skills

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderSearchDecisionAndLocalEmbeddings(t *testing.T) {
	rendered, err := Render("dev")
	require.NoError(t, err)
	i := slices.IndexFunc(rendered, func(s Skill) bool { return s.Name == "msgvault-search" })
	require.NotEqual(t, -1, i)
	search := strings.Join(strings.Fields(rendered[i].Content), " ")

	both, limited, ok := strings.Cut(search, "Without mailbox access")
	require.True(t, ok)
	assert.Contains(t, both, "msgvault show-thread <id> --json")
	assert.Contains(t, both, "kept production weekly. Cite the March 6 reply")
	assert.Contains(t, limited, "cite the owner's session turn")
	assert.Contains(t, limited, "production schedule remain unverified")
	assert.Contains(t, search, "Cite only sources the reader can open")

	for _, guidance := range []string{
		"isolated fixture daemon",
		"local kennembed endpoint",
		"indexing worker sends message text",
		"daemon sends the query",
		`msgvault search '"Cobalt lantern trial"' --mode=fts --json`,
		"msgvault embeddings status --json",
		"msgvault search 'how often should the pilot run each week' --mode=vector --explain --json",
		"Never reindex a live mailbox or switch providers",
	} {
		assert.Contains(t, search, guidance)
	}
}
