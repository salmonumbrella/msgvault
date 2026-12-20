package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkTrackingConfig(t *testing.T) {
	var zero LinkTrackingConfig
	require.False(t, zero.Eligible(42, true, true, false))
	const base = `[integrations.link_tracking]
enabled = true
provider = "dub"
profile = "work"
api_key_env = "TEST_DUB_KEY"
source_ids = [42]
domain = "dub.sh"
skip_hosts = ["private.example.org"]
`
	home := t.TempDir()
	t.Setenv("MSGVAULT_HOME", home)
	load := func(content string) (*Config, error) {
		return LoadConfigFile(ConfigFile{LogicalPath: home + "/config.toml", Exists: true, Content: []byte(content)}, home)
	}
	cfg, err := load(base)
	require.NoError(t, err)
	c := cfg.Integrations.LinkTracking
	assert.True(t, c.PreserveEmbeds)
	assert.False(t, c.AgentReads)
	assert.False(t, c.DelegatedDrafts)
	assert.Equal(t, []string{"private.example.org"}, c.SkipHosts)
	assert.True(t, c.Eligible(42, false, false, false))
	assert.False(t, c.Eligible(42, true, false, false))
	assert.False(t, c.Eligible(42, false, true, false))
	assert.False(t, c.Eligible(43, false, false, false))
	assert.False(t, c.Eligible(42, false, false, true))

	cfg, err = load(base + `provider_drafts = true
delegated_drafts = true
agent_reads = true
preserve_embeds = false
activity = "events"
poll_minutes = 30
`)
	require.NoError(t, err)
	c = cfg.Integrations.LinkTracking
	assert.False(t, c.PreserveEmbeds)
	assert.True(t, c.AgentReads)
	assert.True(t, c.Eligible(42, true, true, false))
	assert.False(t, c.Eligible(42, false, true, false))
	c.ProviderDrafts = false
	assert.False(t, c.Eligible(42, true, true, false))

	for _, bad := range []string{
		strings.ReplaceAll(base, "skip_hosts", "skip_host"),
		strings.ReplaceAll(base, "[42]", "[]"), strings.ReplaceAll(base, "[42]", "[42,0]"),
		strings.ReplaceAll(base, "work", " "), strings.ReplaceAll(base, "dub", "other"),
		strings.ReplaceAll(base, "TEST_DUB_KEY", ""), base + "activity = \"other\"\n",
	} {
		_, err := load(bad)
		assert.ErrorContains(t, err, "integrations.link_tracking")
	}
}
