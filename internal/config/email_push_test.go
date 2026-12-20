package config

import (
	"bytes"
	"log/slog"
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
		split := rapid.IntRange(0, len(ids)).Draw(rt, "split")
		err := (EmailPushConfig{IMAPSourceIDs: ids[:split], FastmailSourceIDs: ids[split:]}).Validate()
		if valid {
			assertions.NoError(err)
		} else {
			assertions.Error(err)
		}
	})
	cfg := EmailPushConfig{IMAPSourceIDs: []int64{1}}
	for _, ids := range [][]int64{{0}, {-1}, {2, 2}, {1}, {2, 3, 4, 5, 6, 7, 8, 9}} {
		cfg.FastmailSourceIDs = ids
		require.Error(t, cfg.Validate())
	}
	cfg.FastmailSourceIDs = []int64{2, 3, 4, 5, 6, 7, 8}
	require.NoError(t, cfg.Validate())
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

func TestEmailPushUnknownFastmailSettingWarns(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	dir := t.TempDir()
	path := filepath.Join(dir, "config.toml")
	require.NoError(t, os.WriteFile(path, []byte("[email_push]\nfastmail_source_id = [7]\nimap_source_ids = [8]\n"), 0o600))
	snapshot, err := ReadConfigFile(path)
	require.NoError(t, err)
	cfg, err := LoadConfigFile(snapshot, dir)
	require.NoError(t, err)
	assert.Equal(t, []int64{8}, cfg.EmailPush.IMAPSourceIDs)
	assert.Empty(t, cfg.EmailPush.FastmailSourceIDs)
	assert.Contains(t, logs.String(), "key=fastmail_source_id")
	assert.Contains(t, logs.String(), "fastmail_source_ids")
}
