package cmd

import (
	"os"

	"github.com/spf13/cobra"
)

var completionCmd = &cobra.Command{
	Use:   "completion [bash|zsh|fish|powershell]",
	Short: "Generate shell completion script",
	Long: `Generate a shell completion script for msgvault.

To load completions:

Bash:
  Completion needs the bash-completion package, loaded before the msgvault
  script. Without it, pressing Tab prints an error.

  Install bash-completion with your package manager on Linux, or with Homebrew on
  macOS (for the built-in Bash 3.2; if you use Homebrew's Bash, install
  bash-completion@2 instead):

    brew install bash-completion

  Save the script in your home directory:

    msgvault completion bash > ~/.msgvault-completion.bash

  On macOS, add these lines to the end of ~/.bash_profile. If you don't have that
  file, use ~/.bash_login if it exists, or else ~/.profile if that exists.
  Creating ~/.bash_profile would stop Bash from reading them.

    . "$(brew --prefix)/etc/profile.d/bash_completion.sh"
    . ~/.msgvault-completion.bash

  On Linux, add these lines to the end of ~/.bashrc:

    . /etc/profile.d/bash_completion.sh
    . ~/.msgvault-completion.bash

  Then open a new terminal. On macOS, if Bash isn't your default shell, start it
  with bash -l so it reads these lines.

Zsh:
  Save the script in your home directory:

    mkdir -p ~/.zfunc
    msgvault completion zsh > ~/.zfunc/_msgvault

  Add these lines to ~/.zshrc. If it already runs compinit or loads Oh My Zsh,
  add only the fpath line, above that:

    fpath=(~/.zfunc $fpath)
    autoload -U compinit; compinit

  Then open a new terminal.

Fish:
    mkdir -p ~/.config/fish/completions
    msgvault completion fish > ~/.config/fish/completions/msgvault.fish

PowerShell:
  PS> msgvault completion powershell | Out-String | Invoke-Expression
`,
	DisableFlagsInUseLine: true,
	ValidArgs:             []string{"bash", "zsh", "fish", "powershell"},
	Args:                  cobra.MatchAll(cobra.ExactArgs(1), cobra.OnlyValidArgs),
	RunE: func(cmd *cobra.Command, args []string) error {
		switch args[0] {
		case "bash":
			return cmd.Root().GenBashCompletionV2(os.Stdout, true)
		case "zsh":
			return cmd.Root().GenZshCompletion(os.Stdout)
		case "fish":
			return cmd.Root().GenFishCompletion(os.Stdout, true)
		case "powershell":
			return cmd.Root().GenPowerShellCompletionWithDesc(os.Stdout)
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(completionCmd)
}
