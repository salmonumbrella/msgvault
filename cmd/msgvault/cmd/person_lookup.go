package cmd

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"strconv"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
)

// onceStringFlag is a string flag that refuses a repeat instead of keeping the
// last value.
type onceStringFlag struct {
	value string
	set   bool
}

func (f *onceStringFlag) Set(value string) error {
	if f.set {
		return errors.New("flag is given more than once")
	}
	f.value, f.set = value, true
	return nil
}

func (f *onceStringFlag) String() string { return f.value }

func (f *onceStringFlag) Type() string { return "string" }

func newPersonLookupCommand() *cobra.Command {
	var address onceStringFlag
	var jsonOutput bool
	command := &cobra.Command{
		Use:     "lookup",
		Short:   "Find saved people or unsaved participants by exact email or phone",
		Example: "  msgvault person lookup --address alex@example.test",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			client, _, err := OpenHTTPStore(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()
			result, err := client.LookupPersonContext(cmd.Context(), address.value)
			if err != nil {
				var apiErr *daemonclient.APIError
				if errors.As(err, &apiErr) && apiErr.APIErrorCode() == "invalid_contact_lookup" {
					return fmt.Errorf("use --address with an email or a phone number starting with + or 00 followed by the country code: %w", err)
				}
				return err
			}
			out := cmd.OutOrStdout()
			if jsonOutput {
				return json.MarshalEncode(jsontext.NewEncoder(out), result, json.Deterministic(true))
			}
			if len(result.Matches) == 0 {
				if _, err := fmt.Fprintln(out, "No saved person or participant has this address."); err != nil {
					return fmt.Errorf("write person lookup: %w", err)
				}
				return nil
			}
			idCell := func(id int64) string {
				if id == 0 {
					return "-"
				}
				return strconv.FormatInt(id, 10)
			}
			w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
			if _, err := fmt.Fprintln(w, "PERSON ID\tPARTICIPANT ID\tNAME"); err != nil {
				return fmt.Errorf("write person lookup: %w", err)
			}
			for _, match := range result.Matches {
				if _, err := fmt.Fprintf(w, "%s\t%s\t%s\n", idCell(match.PersonID), idCell(match.ParticipantID), personDisplayName(&match.DisplayName)); err != nil {
					return fmt.Errorf("write person lookup: %w", err)
				}
			}
			if err := w.Flush(); err != nil {
				return fmt.Errorf("write person lookup: %w", err)
			}
			if len(result.Matches) == 1 && result.Matches[0].ParticipantID != 0 {
				if _, err := fmt.Fprintf(out, "Save with: msgvault person promote %d\n", result.Matches[0].ParticipantID); err != nil {
					return fmt.Errorf("write person lookup: %w", err)
				}
			}
			return nil
		},
	}
	command.Flags().Var(&address, "address", "Email address or phone number starting with + or 00 followed by the country code")
	_ = command.MarkFlagRequired("address")
	command.Flags().BoolVar(&jsonOutput, "json", false, "Print matches as JSON")
	return command
}
