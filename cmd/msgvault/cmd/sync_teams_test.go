package cmd

import (
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/require"
)

func TestSyncTeamsRejectsNegativeLimitBeforeWork(t *testing.T) {
	old := syncTeamsLimit
	t.Cleanup(func() { syncTeamsLimit = old })

	// No invocation, config, or root command. Validation must precede routing.
	cmd := &cobra.Command{Use: syncTeamsCmd.Use}
	cmd.SetContext(t.Context())
	cmd.Flags().IntVar(&syncTeamsLimit, "limit", 0, "")
	require.NoError(t, cmd.ParseFlags([]string{"--limit=-1"}))
	require.ErrorContains(t, syncTeamsCmd.RunE(cmd, []string{"owner@example.test"}), "--limit must be nonnegative")
}
