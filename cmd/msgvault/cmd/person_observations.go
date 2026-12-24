package cmd

import (
	"errors"
	"fmt"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/textutil"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func newPersonObservationsCommand() *cobra.Command {
	parent := &cobra.Command{Use: "observations", Short: "Read what a person said about themselves in chats"}
	var sensitive, jsonOutput bool
	list := &cobra.Command{
		Use:   "list <person-id>",
		Short: "List a person's statements and instructions, newest first",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, client, cleanup, err := openPersonBriefClient(cmd, args[0])
			if err != nil {
				return err
			}
			defer cleanup()
			query := &generated.ListPersonObservationsQuery{}
			if sensitive {
				query.IncludeSensitive = &sensitive
			}
			resp, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.ListPersonObservationsResp, error) {
				return api.ListPersonObservationsWithResponse(cmd.Context(), &generated.ListPersonObservationsRequestOptions{
					PathParams: &generated.ListPersonObservationsPath{ID: id},
					Query:      query,
				})
			})
			if err != nil {
				return err
			}
			if resp.JSON200 == nil {
				return errors.New("person observations response was empty")
			}
			if jsonOutput {
				return writePersonFactCLIRawJSON(cmd, resp.Body)
			}
			w := cmd.OutOrStdout()
			if len(resp.JSON200.Observations) == 0 {
				if _, err := fmt.Fprintln(w, "No observations found."); err != nil {
					return fmt.Errorf("write empty observation list: %w", err)
				}
				return nil
			}
			table := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
			_, _ = fmt.Fprintln(table, "SAID\tMESSAGE\tKIND\tQUOTE")
			for _, row := range resp.JSON200.Observations {
				kind := "statement"
				if row.Instruction {
					kind = "instruction"
				}
				if row.Sensitive {
					kind += " (sensitive)"
				}
				_, _ = fmt.Fprintf(table, "%s\t%d\t%s\t%s\n", row.SaidAt.UTC().Format(time.DateOnly), row.MessageID, kind, textutil.SanitizeTerminal(row.Quote))
			}
			if err := table.Flush(); err != nil {
				return fmt.Errorf("write observations: %w", err)
			}
			return nil
		},
	}
	list.Flags().BoolVar(&sensitive, "include-sensitive", false, "Include statements the model marked sensitive")
	list.Flags().BoolVar(&jsonOutput, flagJSON, false, "Output as JSON")
	parent.AddCommand(list)
	return parent
}
