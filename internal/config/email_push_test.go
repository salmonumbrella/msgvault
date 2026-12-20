package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"pgregory.net/rapid"
)

func TestEmailPushSourceIDsProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		assertions := assert.New(rt)
		ids := rapid.SliceOf(rapid.Int64()).Draw(rt, "ids")
		valid := len(ids) <= 8
		seen := map[int64]bool{}
		for _, id := range ids {
			if id <= 0 || seen[id] {
				valid = false
			}
			seen[id] = true
		}
		err := (EmailPushConfig{IMAPSourceIDs: ids}).Validate()
		if valid {
			assertions.NoError(err)
		} else {
			assertions.Error(err)
		}
	})
}

func TestEmailPushConfigDecoderRejectsInvalidSourceIDs(t *testing.T) {
	for _, values := range []string{"[0]", "[-1]", "[1, 1]", "[1,2,3,4,5,6,7,8,9]"} {
		t.Run(values, func(t *testing.T) {
			assertions := assert.New(t)
			requirements := require.New(t)
			dir := t.TempDir()
			path := filepath.Join(dir, "config.toml")
			requirements.NoError(os.WriteFile(path, []byte("[email_push]\nimap_source_ids = "+values+"\n"), 0o600))
			snapshot, err := ReadConfigFile(path)
			requirements.NoError(err)
			_, err = LoadConfigFile(snapshot, dir)
			requirements.Error(err)
			assertions.Contains(err.Error(), "email_push.imap_source_ids")
		})
	}
}

func TestEmailPushDefaultOffAndLimits(t *testing.T) {
	assertions := assert.New(t)
	requirements := require.New(t)
	cfg := NewDefaultConfig()
	assertions.Empty(cfg.EmailPush.IMAPSourceIDs)
	requirements.NoError(cfg.EmailPush.Validate())
	requirements.NoError((EmailPushConfig{IMAPSourceIDs: []int64{1, 2, 3, 4, 5, 6, 7, 8}}).Validate())
	requirements.Error((EmailPushConfig{IMAPSourceIDs: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9}}).Validate())
}

func TestEmailPushMSMailConfig(t *testing.T) {
	require := require.New(t)
	require.Empty(NewDefaultConfig().EmailPush.MSMailSourceIDs)
	for _, ids := range []string{"[0]", "[-1]", "[23,23]", "[1,2,3,4,5,6,7,8,9]"} {
		dir := t.TempDir()
		path := filepath.Join(dir, "config.toml")
		require.NoError(os.WriteFile(path, []byte("[email_push]\nmsmail_source_ids = "+ids+"\n"), 0600))
		snapshot, err := ReadConfigFile(path)
		require.NoError(err)
		cfg, err := LoadConfigFile(snapshot, dir)
		if ids == "[1,2,3,4,5,6,7,8,9]" {
			require.NoError(err)
			require.Len(cfg.EmailPush.MSMailSourceIDs, 9)
		} else {
			require.ErrorContains(err, "email_push.msmail_source_ids")
		}
	}
}

func TestEmailPushMSMailUnknownKey(t *testing.T) {
	require := require.New(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	require.NoError(os.WriteFile(path, []byte("[email_push]\nmsmail_source_id = [23]\n"), 0o600))
	snapshot, err := ReadConfigFile(path)
	require.NoError(err)
	_, err = LoadConfigFile(snapshot, dir)
	require.ErrorContains(err, "email_push.msmail_source_id")
	require.ErrorContains(err, "email_push.msmail_source_ids")
}
