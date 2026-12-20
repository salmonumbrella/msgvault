package config

// RedditConfig enables scheduled reads of followed public subreddits.
// Manual reads also use these application credentials.
type RedditConfig struct {
	Enabled          bool   `toml:"enabled"`
	Schedule         string `toml:"schedule"`
	ClientID         string `toml:"client_id"`
	ClientSecretFile string `toml:"client_secret_file"`
	ClientSecretEnv  string `toml:"client_secret_env"`
	Contact          string `toml:"contact"`
}
