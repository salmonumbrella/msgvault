package cmd

import (
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// cliJSONRequested reports whether the command declared --json and the caller
// enabled it, including when flag parsing aborted on an earlier unknown flag.
func cliJSONRequested(cmd *cobra.Command, args []string) bool {
	if cmd == nil {
		return false
	}
	flag := cmd.Flags().Lookup("json")
	if flag == nil {
		return false
	}
	if flag.Changed {
		value, _ := cmd.Flags().GetBool("json")
		return value
	}
	value, _ := strconv.ParseBool(flag.DefValue)
	return cliBoolArg(args, "--json", value)
}

// cliBoolArg uses the last valid setting before the end of flags.
func cliBoolArg(args []string, flag string, value bool) bool {
	for _, token := range args {
		if token == "--" {
			break
		}
		if token == flag {
			value = true
		} else if raw, ok := strings.CutPrefix(token, flag+"="); ok {
			if parsed, err := strconv.ParseBool(raw); err == nil {
				value = parsed
			}
		}
	}
	return value
}
