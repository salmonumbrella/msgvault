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
	f := newSetupProvidersFixture(t, setupProvidersMinimalConfig+"\n[vector.multimodal]\nprovider = \"voyage\"\n")
	t.Setenv(setupVoyageKeyEnv, setupProvidersTestKey)
	seeds, out, yes := multimodalProbeSeeds, multimodalProbeOut, multimodalProbeYes
	t.Cleanup(func() {
		multimodalProbeSeeds, multimodalProbeOut, multimodalProbeYes = seeds, out, yes
	})

	cmd := commandWithInvocation(t, cloneCommandDefinition(multimodalProbeCmd, "probe"), f.load(t), invocationOptions{})
	seedDir := filepath.Join(f.dir, "seeds")
	require.NoError(t, os.Mkdir(seedDir, 0o700))
	require.NoError(t, cmd.ParseFlags([]string{"--seeds", seedDir, "--out", filepath.Join(f.dir, "manifest.json"), "--yes"}))
	require.ErrorContains(t, cmd.RunE(cmd, nil), "read Voyage probe seed image_webp.webp")
}
