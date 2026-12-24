package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/skills"
)

// setTestHome points os.UserHomeDir() at home for the duration of the
// test. HOME is read on Unix; USERPROFILE is read on Windows. Setting
// both keeps these tests platform-independent and prevents accidental
// writes to (or deletion of) a real user's home directory when run on
// Windows without USERPROFILE set.
func setTestHome(t *testing.T, home string) {
	t.Helper()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
}

func TestRunSkillsInstall_DetectsAgents(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	home := t.TempDir()
	setTestHome(t, home)
	require.NoError(os.Mkdir(filepath.Join(home, ".claude"), 0o755))
	require.NoError(os.Mkdir(filepath.Join(home, ".codex"), 0o755))

	var out bytes.Buffer
	require.NoError(runSkillsInstall(&out, nil, "", false, false))

	for _, agent := range []string{".claude", ".codex"} {
		path := filepath.Join(
			home, agent, "skills", "msgvault-search", "SKILL.md")
		content, err := os.ReadFile(path)
		require.NoError(err, "skill must be installed for %s", agent)
		assert.Contains(string(content), skills.Marker)
	}
	assert.Contains(out.String(), "installed")
}

func TestRunSkillsInstall_NoAgentsDetected(t *testing.T) {
	setTestHome(t, t.TempDir())
	var out bytes.Buffer
	err := runSkillsInstall(&out, nil, "", false, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--dir")
}

func TestRunSkillsInstall_ExplicitDir(t *testing.T) {
	setTestHome(t, t.TempDir()) // no agent dirs; --dir must not need them
	dir := filepath.Join(t.TempDir(), "custom-skills")
	var out bytes.Buffer
	require.NoError(t, runSkillsInstall(&out, nil, dir, false, false))
	assert.FileExists(t,
		filepath.Join(dir, "msgvault-analytics", "SKILL.md"))
}

func TestRunSkillsInstall_ReportsSkipped(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	home := t.TempDir()
	setTestHome(t, home)
	require.NoError(os.Mkdir(filepath.Join(home, ".claude"), 0o755))

	var out bytes.Buffer
	require.NoError(runSkillsInstall(&out, nil, "", false, false))
	edited := filepath.Join(
		home, ".claude", "skills", "msgvault-search", "SKILL.md")
	require.NoError(os.WriteFile(edited, []byte("mine\n"), 0o644))

	out.Reset()
	require.NoError(runSkillsInstall(&out, nil, "", false, false))
	assert.Contains(out.String(), "skipped")
	assert.Contains(out.String(), "--force")
}

func TestRunSkillsUninstall(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	home := t.TempDir()
	setTestHome(t, home)
	require.NoError(os.Mkdir(filepath.Join(home, ".codex"), 0o755))

	var out bytes.Buffer
	require.NoError(runSkillsInstall(&out, nil, "", false, false))
	require.NoError(runSkillsUninstall(&out, nil, ""))
	assert.NoDirExists(
		filepath.Join(home, ".codex", "skills", "msgvault-search"))
}

func TestSkillsCommandSkipsConfigLoad(t *testing.T) {
	assert := assert.New(t)
	require := require.New(t)
	installCmd, _, err := rootCmd.Find([]string{"skills", "install"})
	require.NoError(err)
	require.Equal("install", installCmd.Name())
	assert.True(skipsConfigLoad(installCmd),
		"skills install must not load config or touch msgvault home")

	uninstallCmd, _, err := rootCmd.Find([]string{"skills", "uninstall"})
	require.NoError(err)
	assert.True(skipsConfigLoad(uninstallCmd))

	agentSetup, _, err := rootCmd.Find([]string{"agent", "setup"})
	require.NoError(err)
	assert.True(skipsConfigLoad(agentSetup))

	searchCmd, _, err := rootCmd.Find([]string{"search"})
	require.NoError(err)
	assert.False(skipsConfigLoad(searchCmd))
}

func TestSkillsBriefing(t *testing.T) {
	home := t.TempDir()
	setTestHome(t, home)
	var out bytes.Buffer
	for _, file := range []string{".claude/settings.json", ".codex/hooks.json"} {
		path := filepath.Join(home, file)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
		original := `{"other":true,"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo hello"}]}]}}`
		require.NoError(t, os.WriteFile(path, []byte(original), 0600))
		read := func() string { data, err := os.ReadFile(path); require.NoError(t, err); return string(data) }
		agent := strings.TrimPrefix(filepath.Dir(file), ".")
		agents := []string{agent}
		require.NoError(t, runSkillsInstall(&out, agents, "", false, false))
		assert.JSONEq(t, original, read())
		require.NoError(t, runSkillsInstall(&out, agents, "", false, true))
		got := read()
		assert.Equal(t, 1, strings.Count(got, briefingCommand))
		assert.Contains(t, got, "startup|clear|compact")
		assert.Regexp(t, `"timeout":\s*30\b`, got)
		require.NoError(t, runSkillsUninstall(&out, agents, ""))
		assert.JSONEq(t, original, read())
		require.NoError(t, os.WriteFile(path, []byte(got), 0600))
		require.NoError(t, runSkillsUninstall(&out, agents, ""))
		assert.JSONEq(t, got, read())
	}
	assert.Contains(t, out.String(), "/hooks")
	assert.Contains(t, out.String(), "did not write")

	checkBriefingErrors(t, home)

	t.Run("broken skill still removes both hooks", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		var out bytes.Buffer
		original := `{"other":true,"hooks":{}}`
		files := []string{".claude/settings.json", ".codex/hooks.json"}
		for _, file := range files {
			path := filepath.Join(home, file)
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0700))
			require.NoError(t, os.WriteFile(path, []byte(original), 0600))
		}
		require.NoError(t, runSkillsInstall(&out, nil, "", false, true))
		broken := filepath.Join(home, ".claude", "skills", "msgvault-broken", "SKILL.md")
		require.NoError(t, os.MkdirAll(broken, 0700))
		require.ErrorContains(t, runSkillsUninstall(&out, nil, ""), broken)
		for _, file := range files {
			data, err := os.ReadFile(filepath.Join(home, file))
			require.NoError(t, err)
			assert.JSONEq(t, original, string(data))
		}
	})
}

func checkBriefingErrors(t *testing.T, home string) {
	t.Helper()
	var out bytes.Buffer
	claude := filepath.Join(home, ".claude", "settings.json")
	codex := filepath.Join(home, ".codex", "hooks.json")
	foreign := `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"msgvault timeline --brief"}]}]}}`
	require.NoError(t, os.WriteFile(claude, []byte(foreign), 0600))
	require.NoError(t, os.WriteFile(codex, []byte(`{}`), 0600))
	out.Reset()
	require.ErrorContains(t, runSkillsInstall(&out, nil, "", false, true), "install briefing for claude")
	data, err := os.ReadFile(claude)
	require.NoError(t, err)
	assert.Equal(t, foreign, string(data))
	paths := []string{
		filepath.Join(home, ".claude", "skills", "msgvault-search", "SKILL.md"),
		filepath.Join(home, ".codex", "skills", "msgvault-search", "SKILL.md"),
	}
	for _, path := range paths {
		assert.FileExists(t, path)
		assert.Contains(t, out.String(), path)
	}
	data, err = os.ReadFile(codex)
	require.NoError(t, err)
	assert.Contains(t, string(data), briefingCommand)
	assert.Contains(t, out.String(), "codex: briefing hook in "+codex)

	require.NoError(t, os.WriteFile(claude, []byte("{"), 0600))
	out.Reset()
	require.ErrorContains(t, runSkillsUninstall(&out, nil, ""), "remove briefing for claude")
	for _, path := range paths {
		assert.NoFileExists(t, path)
	}
	data, err = os.ReadFile(codex)
	require.NoError(t, err)
	assert.NotContains(t, string(data), briefingCommand)
	assert.Contains(t, out.String(), "codex: removed briefing hook from "+codex)

	root := filepath.Join(home, ".codex", "skills")
	require.NoError(t, os.Rename(root, root+".old"))
	require.NoError(t, os.WriteFile(root, nil, 0600))
	err = runSkillsInstall(&out, nil, "", false, true)
	require.ErrorContains(t, err, "install briefing for claude")
	require.ErrorContains(t, err, "install skills for codex")
}

func TestSkillsBriefingRejectsOverrides(t *testing.T) {
	for _, name := range []string{"dir", "home", "config", "local", "remote"} {
		t.Run(name, func(t *testing.T) {
			flags := skillsInstallCmd.Flags()
			for _, key := range []string{"briefing", name} {
				flag := flags.Lookup(key)
				t.Cleanup(func() { flag.Changed = false; require.NoError(t, flag.Value.Set(flag.DefValue)) })
			}
			require.NoError(t, flags.Parse([]string{"--briefing", "--" + name + "=true"}))
			require.ErrorContains(t, skillsInstallCmd.ValidateFlagGroups(), name)
		})
	}
	t.Run("empty agent", func(t *testing.T) {
		home := t.TempDir()
		setTestHome(t, home)
		root := filepath.Join(home, ".claude")
		require.NoError(t, os.Mkdir(root, 0700))
		flags := skillsInstallCmd.Flags()
		t.Cleanup(func() {
			flags.Lookup("agent").Changed = false
			flags.Lookup("briefing").Changed = false
			require.NoError(t, flags.Lookup("briefing").Value.Set("false"))
		})
		require.NoError(t, flags.Parse([]string{"--briefing", "--agent="}))
		require.ErrorContains(t, skillsInstallCmd.RunE(skillsInstallCmd, nil), "--agent needs claude or codex")
		entries, err := os.ReadDir(root)
		require.NoError(t, err)
		assert.Empty(t, entries)
	})
	for name, want := range map[string]string{
		"dir":   "--dir needs a directory",
		"agent": "--agent needs claude or codex",
	} {
		t.Run("empty uninstall "+name, func(t *testing.T) {
			home := t.TempDir()
			setTestHome(t, home)
			root := filepath.Join(home, ".claude")
			require.NoError(t, os.Mkdir(root, 0700))
			var out bytes.Buffer
			require.NoError(t, runSkillsInstall(&out, nil, "", false, true))
			flags := skillsUninstallCmd.Flags()
			t.Cleanup(func() { flags.Lookup(name).Changed = false })
			require.NoError(t, flags.Parse([]string{"--" + name + "="}))
			require.ErrorContains(t, skillsUninstallCmd.RunE(skillsUninstallCmd, nil), want)
			assert.FileExists(t, filepath.Join(root, "skills", "msgvault-search", "SKILL.md"))
			data, err := os.ReadFile(filepath.Join(root, "settings.json"))
			require.NoError(t, err)
			assert.Contains(t, string(data), briefingCommand)
		})
	}
}
