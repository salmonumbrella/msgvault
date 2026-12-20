package config

import (
	"errors"
	"regexp"
	"slices"
	"strings"
)

// LinkTrackingConfig contains daemon consent and a credential reference only.
type LinkTrackingConfig struct {
	Enabled         bool     `toml:"enabled"`
	Provider        string   `toml:"provider"`
	Profile         string   `toml:"profile"`
	APIKeyEnv       string   `toml:"api_key_env"`
	Domain          string   `toml:"domain"`
	SourceIDs       []int64  `toml:"source_ids"`
	ProviderDrafts  bool     `toml:"provider_drafts"`
	DelegatedDrafts bool     `toml:"delegated_drafts"`
	AgentReads      bool     `toml:"agent_reads"`
	PreserveEmbeds  bool     `toml:"preserve_embeds"`
	SkipHosts       []string `toml:"skip_hosts"`
	PollMinutes     int      `toml:"poll_minutes"`
	Activity        string   `toml:"activity"`
}

var linkKeyName = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

func (c LinkTrackingConfig) validate() error {
	const prefix = "integrations.link_tracking: "
	if !c.Enabled {
		return nil
	}
	switch {
	case c.Provider != "dub" && c.Provider != "shlink":
		return errors.New(prefix + "provider must be dub or shlink")
	case strings.TrimSpace(c.Profile) == "":
		return errors.New(prefix + "profile is required")
	case !linkKeyName.MatchString(c.APIKeyEnv):
		return errors.New(prefix + "api_key_env must name an environment variable")
	case len(c.SourceIDs) == 0 || slices.Min(c.SourceIDs) <= 0:
		return errors.New(prefix + "source_ids must specify positive source IDs")
	case c.PollMinutes <= 0:
		return errors.New(prefix + "poll_minutes must be positive")
	case c.Activity != "summary" && !(c.Provider == "dub" && c.Activity == "events"):
		return errors.New(prefix + "activity must be summary or, for Dub, events")
	}
	return nil
}

// Eligible checks the owner's consent separately from write authorization.
func (c LinkTrackingConfig) Eligible(sourceID int64, draft, delegated, bypass bool) bool {
	if bypass || !c.Enabled || c.validate() != nil || !slices.Contains(c.SourceIDs, sourceID) {
		return false
	}
	if !draft {
		return !delegated
	}
	return c.ProviderDrafts && (!delegated || c.DelegatedDrafts)
}
