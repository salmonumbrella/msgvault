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

  macOS with Homebrew (for the built-in Bash 3.2; if you use Homebrew's Bash,
  install bash-completion@2 instead):

  If you have no ~/.bash_profile, use ~/.bash_login in these commands if it
  exists, or else ~/.profile if that exists. Creating ~/.bash_profile would stop
  Bash from reading them.

    brew install bash-completion
    echo ". $(brew --prefix)/etc/profile.d/bash_completion.sh" >> ~/.bash_profile
    msgvault completion bash > ~/.msgvault-completion.bash
    echo '. ~/.msgvault-completion.bash' >> ~/.bash_profile
    . ~/.bash_profile

  Linux (install bash-completion with your package manager first):

    msgvault completion bash > ~/.msgvault-completion.bash
    echo '. /etc/profile.d/bash_completion.sh' >> ~/.bashrc
    echo '. ~/.msgvault-completion.bash' >> ~/.bashrc
    . ~/.bashrc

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
