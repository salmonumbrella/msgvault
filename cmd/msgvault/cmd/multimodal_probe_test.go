package cmd

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMultimodalProbeOutputFlags(t *testing.T) {
	for _, flag := range []string{"--output", "--out"} {
		t.Run(flag, func(t *testing.T) {
			previous := multimodalProbeOut
			t.Cleanup(func() { multimodalProbeOut = previous })

			cmd := cloneCommandDefinition(multimodalProbeCmd, "probe")
			path := filepath.Join(t.TempDir(), "capability manifest.json")
			require.NoError(t, cmd.ParseFlags([]string{flag, path}))
			assert.Equal(t, path, multimodalProbeOut)
		})
	}
}

func TestMultimodalProbeNamesRequiredProviderSetting(t *testing.T) {
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.Vector.Multimodal.Provider = "builtin"
	cmd := commandWithInvocation(t, cloneCommandDefinition(multimodalProbeCmd, "probe"), cfg, invocationOptions{})
	require.ErrorContains(t, cmd.RunE(cmd, nil), `vector.multimodal.provider = "voyage"`)
}

func TestMultimodalProbeRequiresVoyageSeeds(t *testing.T) {
	cfg := lifecycleTestConfig(t.TempDir())
	cfg.Vector.ApplyDefaults()
	t.Setenv(setupVoyageKeyEnv, setupProvidersTestKey)
	seeds, out, yes := multimodalProbeSeeds, multimodalProbeOut, multimodalProbeYes
	t.Cleanup(func() {
		multimodalProbeSeeds, multimodalProbeOut, multimodalProbeYes = seeds, out, yes
	})

	cmd := commandWithInvocation(t, cloneCommandDefinition(multimodalProbeCmd, "probe"), cfg, invocationOptions{})
	path := filepath.Join(cfg.HomeDir, "manifest.json")
	seedDir := filepath.Join(cfg.HomeDir, "seeds")
	require.NoError(t, os.Mkdir(seedDir, 0o700))
	require.NoError(t, cmd.ParseFlags([]string{"--seeds", seedDir, "--out", path, "--yes"}))
	require.ErrorContains(t, cmd.RunE(cmd, nil), "read Voyage probe seed image_webp.webp")

	require.NoError(t, os.WriteFile(path, nil, 0o600))
	require.ErrorContains(t, cmd.RunE(cmd, nil), "refusing to overwrite an existing file")
}
