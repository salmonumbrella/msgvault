package config

import "errors"

// EmailPushConfig opts exact stored email sources into provider hints. Empty
// lists disable listeners. Every selected source still needs an enabled account
// polling schedule, checked against the archive when the daemon starts.
type EmailPushConfig struct {
	IMAPSourceIDs   []int64           `toml:"imap_source_ids"`
	MSMailSourceIDs []int64           `toml:"msmail_source_ids"`
	Gmail           []GmailPushConfig `toml:"gmail"`
}

func (c EmailPushConfig) Validate() error {
	if len(c.IMAPSourceIDs) > 8 {
		return errors.New("email_push.imap_source_ids supports at most eight sources")
	}
	if err := validatePushIDs("imap_source_ids", c.IMAPSourceIDs); err != nil {
		return err
	}
	if err := validatePushIDs("msmail_source_ids", c.MSMailSourceIDs); err != nil {
		return err
	}
	return ValidateGmailPushConfigs(c.Gmail)
}

func validatePushIDs(key string, ids []int64) error {
	seen := make(map[int64]bool, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			return errors.New("email_push." + key + " requires unique positive source IDs")
		}
		seen[id] = true
	}
	return nil
}
