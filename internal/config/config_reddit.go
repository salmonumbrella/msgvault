package config

import (
	"cmp"
	"errors"
	"fmt"
	"go.kenn.io/msgvault/internal/envutil"
	"go.kenn.io/msgvault/internal/providercredentials"
	"strings"
)

// RedditConfig configures application-only access to public subreddits.
type RedditConfig struct {
	ClientID         string `toml:"client_id"`
	ClientSecretFile string `toml:"client_secret_file"`
	ClientSecretEnv  string `toml:"client_secret_env"`
	Contact          string `toml:"contact"`
}

func (r RedditConfig) validate() error {
	if r.ClientSecretFile != "" && r.ClientSecretEnv != "" {
		return errors.New("reddit: set client_secret_file or client_secret_env, not both")
	}
	if r.ClientSecretEnv != "" && !envutil.ValidName(r.ClientSecretEnv) {
		return errors.New("reddit.client_secret_env must name an environment variable")
	}
	if strings.ContainsFunc(r.Contact, func(r rune) bool { return r < 32 || r == 127 }) {
		return errors.New("reddit.contact must not contain control characters")
	}
	return nil
}

// RedditClientSecret resolves the owner-only file or daemon environment secret.
func (c *Config) RedditClientSecret() (string, error) {
	secret, err := providercredentials.ResolveSecret("", c.credentialPath(c.Reddit.ClientSecretFile), cmp.Or(c.Reddit.ClientSecretEnv, "MSGVAULT_REDDIT_CLIENT_SECRET"))
	if err != nil {
		return "", fmt.Errorf("[reddit] client_secret_file or client_secret_env: %w", err)
	}
	return secret, nil
}
