package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRedditSchedule(t *testing.T) {
	cfg := NewDefaultConfig()
	cfg.Reddit.Schedule = "not a schedule"
	require.ErrorContains(t, validateEditableCandidate(cfg), "reddit.schedule")
	cfg.Reddit.Schedule = "15 * * * *"
	require.NoError(t, validateEditableCandidate(cfg))
}
