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
	assert.Contains(t, both, "In both answers, cite both turns of the authorized session")
	assert.Contains(t, both, "The assistant suggested daily production runs. The owner limited daily runs to the trial.")
	assert.Contains(t, limited, "stop at the owner's correction")
	assert.Contains(t, limited, "production schedule remain unverified")
	assert.Contains(t, search, "Cite only sources the reader can open")

	for _, guidance := range []string{
		"isolated fixture daemon",
		"local kennembed endpoint",
		"indexing worker sends message text",
		"daemon sends the query",
		`msgvault search '"Cobalt lantern trial"' --mode=fts --json`,
		"`embeddings` group) without explicit user direction",
		"Run `msgvault embeddings status --json` only if the user explicitly requests that fixture check",
		"Aggregate counts show overall pending work",
		"Add `--source <fixture-source-id>` only if the user explicitly requests a source check",
		"Without those filtered counts, leave source eligibility unverified",
		"Neither check proves the March 6 reply was indexed",
		"msgvault search 'how often should the pilot run each week' --mode=vector --explain --json",
		"Never reindex a live mailbox or switch providers",
	} {
		assert.Contains(t, search, guidance)
	}
}
