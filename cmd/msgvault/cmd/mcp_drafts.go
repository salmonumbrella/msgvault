package cmd

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/identifiers"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
)

const draftFlagEnabled = "true"

var mcpDraftCommandConstructors = map[string]func() *cobra.Command{
	api.CLIRunDraftReplyCommand:   newDraftReplyCommand,
	api.CLIRunDraftComposeCommand: newDraftComposeCommand,
	api.CLIRunDraftForwardCommand: newDraftForwardCommand,
	api.CLIRunDraftGetCommand:     newDraftGetCommand,
	api.CLIRunDraftEditCommand:    newDraftEditCommand,
	api.CLIRunDraftDeleteCommand:  newDraftDeleteCommand,
	api.CLIRunDraftRecoverCommand: newDraftRecoverCommand,
	api.CLIRunDraftSendAsCommand:  newDraftSendAsCommand,
}

func mcpDraftCommands(delegated bool) []string {
	commands := slices.Sorted(maps.Keys(mcpDraftCommandConstructors))
	if delegated {
		commands = slices.DeleteFunc(commands, func(command string) bool { return !agentDelegatedCommand(command) })
	}
	return commands
}

type daemonMCPDraftRunner struct{ client *daemonclient.Client }

func (r daemonMCPDraftRunner) RunDraftCommand(ctx context.Context, request mcpserver.DraftCommandRequest) (mcpserver.DraftCommandResult, error) {
	var result mcpserver.DraftCommandResult
	constructor, ok := mcpDraftCommandConstructors[request.Command]
	if !ok {
		return result, fmt.Errorf("unknown draft command %q", request.Command)
	}
	if strings.HasPrefix(request.Positional, "-") {
		return result, &mcpserver.DraftCommandError{Message: "invalid_args: positional value must not begin with \"-\""}
	}
	command := constructor()
	for _, name := range slices.Sorted(maps.Keys(request.Flags)) {
		for _, value := range request.Flags[name] {
			if err := command.Flags().Set(name, value); err != nil {
				return result, &mcpserver.DraftCommandError{Message: err.Error()}
			}
		}
	}
	if err := command.Flags().Set("json", draftFlagEnabled); err != nil {
		return result, fmt.Errorf("set draft JSON output: %w", err)
	}
	var positional []string
	if request.Positional != "" {
		positional = []string{request.Positional}
	}
	if err := command.ValidateArgs(positional); err != nil {
		return result, &mcpserver.DraftCommandError{Message: err.Error()}
	}
	if err := command.ValidateRequiredFlags(); err != nil {
		return result, &mcpserver.DraftCommandError{Message: err.Error()}
	}
	args, err := daemonCLIArgsFromCobra(command, positional)
	if err != nil {
		return result, err
	}
	if request.IdentifierReview != "" {
		args = append(args, "--identifier-review="+request.IdentifierReview)
	}
	var stdout, stderr strings.Builder
	err = r.client.RunCLICommand(ctx, daemonclient.CLIRunRequest{Args: args}, func(stream, data string) error {
		switch stream {
		case cliStreamStdout:
			stdout.WriteString(data)
		case cliStreamStderr:
			stderr.WriteString(data)
		}
		return nil
	})
	result = mcpserver.DraftCommandResult{Stdout: stdout.String(), Stderr: stderr.String()}
	if _, reported := errors.AsType[*daemonclient.CLIRunError](err); reported {
		return result, &mcpserver.DraftCommandError{Message: err.Error(), Stderr: result.Stderr}
	}
	return result, err
}

func (r daemonMCPDraftRunner) PreviewDraftIdentifiers(ctx context.Context, request mcpserver.DraftCommandRequest) (identifiers.DraftReview, error) {
	request.Flags = maps.Clone(request.Flags)
	request.Flags["validate-only"] = []string{draftFlagEnabled}
	request.IdentifierReview = "preview"
	result, err := r.RunDraftCommand(ctx, request)
	var review identifiers.DraftReview
	if err != nil {
		return review, err
	}
	if err := json.Unmarshal([]byte(result.Stdout), &review); err != nil || review.Token == "" {
		return review, errors.New("daemon did not provide identifier review")
	}
	return review, nil
}
