package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/kit/agenthook"

	"go.kenn.io/msgvault/internal/skills"
)

const briefingCommand = "msgvault timeline --brief"

var skillsCmd = &cobra.Command{
	Use:   "skills",
	Short: "Manage agent skills for coding assistants",
	Long: `Manage msgvault agent skills (SKILL.md files, per the open
agent-skills standard) that teach coding agents such as Claude Code
and Codex the msgvault timeline, search, attachment, analytics, and
feedback workflows.`,
}

var skillsInstallCmd = &cobra.Command{
	Use:   "install",
	Short: "Install msgvault agent skills",
	Long: `Install msgvault agent skills into detected agent skill
directories (~/.claude/skills and ~/.codex/skills). CLAUDE_CONFIG_DIR
and CODEX_HOME override those agent directories. Use --dir for an explicit directory.

Previously installed skills are updated in place. Files without the
msgvault generation marker (e.g. hand-edited copies) are skipped
unless --force is given.

Use --briefing to also add a session-start hook that runs
'msgvault timeline --brief' when a session starts, is cleared, or is
compacted. Its output joins the session transcript, which goes to your
model provider. Run the command yourself first to see what it shares.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		agents, err := cmd.Flags().GetStringSlice("agent")
		if err != nil {
			return fmt.Errorf("read --agent flag: %w", err)
		}
		dir, err := cmd.Flags().GetString("dir")
		if err != nil {
			return fmt.Errorf("read --dir flag: %w", err)
		}
		force, err := cmd.Flags().GetBool("force")
		if err != nil {
			return fmt.Errorf("read --force flag: %w", err)
		}
		briefing, err := cmd.Flags().GetBool("briefing")
		if err != nil {
			return fmt.Errorf("read --briefing flag: %w", err)
		}
		if briefing && cmd.Flags().Changed("agent") && len(agents) == 0 {
			return errors.New("--agent needs claude or codex")
		}
		return runSkillsInstall(cmd.OutOrStdout(), agents, dir, force, briefing)
	},
}

var skillsUninstallCmd = &cobra.Command{
	Use:   "uninstall",
	Short: "Remove installed msgvault agent skills",
	Long: `Remove msgvault-* skill directories previously written by
'msgvault skills install'. Skill files without the msgvault generation
marker are left untouched.

This also removes the session-start hook that --briefing added or took
over. With --dir, only skill files are removed.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		agents, err := cmd.Flags().GetStringSlice("agent")
		if err != nil {
			return fmt.Errorf("read --agent flag: %w", err)
		}
		dir, err := cmd.Flags().GetString("dir")
		if err != nil {
			return fmt.Errorf("read --dir flag: %w", err)
		}
		if cmd.Flags().Changed("dir") && dir == "" {
			return errors.New("--dir needs a directory")
		}
		if cmd.Flags().Changed("agent") && len(agents) == 0 {
			return errors.New("--agent needs claude or codex")
		}
		return runSkillsUninstall(cmd.OutOrStdout(), agents, dir)
	},
}

// resolveSkillsRoots picks the target skills roots: an explicit --dir,
// or the detected agent directories under the user's home.
func resolveSkillsRoots(agents []string, dir string) ([]skills.AgentDir, error) {
	if dir != "" {
		return []skills.AgentDir{{Agent: "custom", Dir: dir}}, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("resolve home directory: %w", err)
	}
	roots, err := skills.DetectAgents(home, agents)
	if err != nil {
		return nil, err
	}
	if len(roots) == 0 {
		return nil, errors.New(
			"no supported agents detected. Create the agent's directory (~/.claude or ~/.codex) " +
				"or point CLAUDE_CONFIG_DIR or CODEX_HOME at an existing one. " +
				"Without --briefing, use --dir to choose a skills directory")
	}
	return roots, nil
}

func runSkillsInstall(out io.Writer, agents []string, dir string, force, briefing bool) error {
	roots, err := resolveSkillsRoots(agents, dir)
	if err != nil {
		return err
	}
	rendered, err := skills.Render(Version)
	if err != nil {
		return err
	}
	var hookErrors []error
	for _, root := range roots {
		results, err := skills.Install(root.Dir, rendered, force)
		if err != nil {
			return errors.Join(append(hookErrors, fmt.Errorf("install skills for %s: %w", root.Agent, err))...)
		}
		for _, r := range results {
			if r.Status == skills.StatusSkipped {
				_, _ = fmt.Fprintf(out,
					"%s: skipped %s (no msgvault marker; hand-edited? use --force to overwrite)\n",
					root.Agent, r.Path)
				continue
			}
			_, _ = fmt.Fprintf(out, "%s: %s %s\n", root.Agent, r.Status, r.Path)
		}
		if briefing {
			result, err := agenthook.Install(agenthook.Agent(root.Agent), agenthook.InstallOptions{
				Command: briefingCommand,
				Marker:  briefingCommand,
				Hooks: []agenthook.Hook{{
					Event:   agenthook.EventSessionStart,
					Matcher: "startup|clear|compact",
					Timeout: 30 * time.Second,
				}},
			})
			if err != nil {
				hookErrors = append(hookErrors, fmt.Errorf("install briefing for %s: %w", root.Agent, err))
				continue
			}
			_, _ = fmt.Fprintf(out, "%s: briefing hook in %s\n", root.Agent, result.ConfigPath)
			if result.Agent == agenthook.AgentCodex {
				_, _ = fmt.Fprintln(out, "Codex: trust it with /hooks before it runs")
			}
		}
	}
	return errors.Join(hookErrors...)
}

func runSkillsUninstall(out io.Writer, agents []string, dir string) error {
	roots, err := resolveSkillsRoots(agents, dir)
	if err != nil {
		return err
	}
	var hookErr error
	if dir == "" {
		hookErr = removeBriefing(out, roots)
	}
	for _, root := range roots {
		removed, err := skills.Uninstall(root.Dir)
		if err != nil {
			return errors.Join(hookErr, fmt.Errorf("uninstall skills for %s: %w", root.Agent, err))
		}
		if len(removed) == 0 {
			_, _ = fmt.Fprintf(out, "%s: no msgvault skills found\n", root.Agent)
		}
		for _, path := range removed {
			_, _ = fmt.Fprintf(out, "%s: removed %s\n", root.Agent, path)
		}
	}
	return hookErr
}

func removeBriefing(out io.Writer, roots []skills.AgentDir) error {
	var hookErrors []error
	for _, root := range roots {
		result, err := agenthook.Uninstall(agenthook.Agent(root.Agent), agenthook.InstallOptions{Marker: briefingCommand})
		if errors.Is(err, agenthook.ErrForeignHook) {
			_, _ = fmt.Fprintf(out, "%s: kept a briefing hook msgvault did not write in %s\n", root.Agent, result.ConfigPath)
		} else if err != nil {
			hookErrors = append(hookErrors, fmt.Errorf("remove briefing for %s: %w", root.Agent, err))
			continue
		}
		if result.Changed {
			_, _ = fmt.Fprintf(out, "%s: removed briefing hook from %s\n", root.Agent, result.ConfigPath)
		}
	}
	return errors.Join(hookErrors...)
}

func init() {
	skillsInstallCmd.Flags().StringSlice(
		"agent", nil, "restrict to specific agents (claude, codex)")
	skillsInstallCmd.Flags().String(
		"dir", "", "install into this skills directory instead of detected agents")
	skillsInstallCmd.Flags().Bool(
		"force", false, "overwrite skill files that lack the msgvault marker")
	skillsInstallCmd.Flags().Bool("briefing", false, "add a session-start hook that shares recent activity with your model provider")
	skillsInstallCmd.MarkFlagsMutuallyExclusive("agent", "dir")

	skillsUninstallCmd.Flags().StringSlice(
		"agent", nil, "restrict to specific agents (claude, codex)")
	skillsUninstallCmd.Flags().String(
		"dir", "", "uninstall from this skills directory instead of detected agents")
	skillsUninstallCmd.MarkFlagsMutuallyExclusive("agent", "dir")

	skillsCmd.AddCommand(skillsInstallCmd)
	skillsCmd.AddCommand(skillsUninstallCmd)
	rootCmd.AddCommand(skillsCmd)
	for _, name := range []string{"dir", "home", "config", localValue, remoteFlag} {
		skillsInstallCmd.MarkFlagsMutuallyExclusive("briefing", name)
	}
}
