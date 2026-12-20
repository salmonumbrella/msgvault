package skills

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRenderArchiveSetup(t *testing.T) {
	rendered, err := Render("1.2.3")
	require.NoError(t, err)
	for _, skill := range rendered {
		t.Run(skill.Name, func(t *testing.T) {
			content := strings.Join(strings.Fields(skill.Content), " ")
			reads, setup, found := strings.Cut(content, "### Only for explicitly authorized setup")
			require.True(t, found)
			assert.Contains(t, reads, "A search request never authorizes ingestion")
			assert.Contains(t, reads, "MSGVAULT_HOME")
			assert.Contains(t, reads, "If the intended remote is unavailable, stop")
			assert.Contains(t, reads, "msgvault list-accounts --json")
			assert.Contains(t, setup, `msgvault --local --home "$tmp" import-mbox demo@example.test demo.mbox`)
			assert.Contains(t, setup, "msgvault sync --source-id <id>")
		})
	}
}
