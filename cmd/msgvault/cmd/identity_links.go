package cmd

import (
	"fmt"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func newIdentityLinkCommand(action string) *cobra.Command {
	short := "Link two participants who belong to the same person"
	if action == "unlink" {
		short = "Remove the direct link between two participants if present"
	}
	var asJSON bool
	cmd := &cobra.Command{
		Use:   action + " <participant-a> <participant-b>",
		Short: short,
		Long: short + `.

Use two distinct positive participant IDs. Removing a direct link can leave
participants connected through other links. Neither command merges saved
profiles. A stale cache means the change committed but analytics may lag.`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			a, err := positivePersonCLIArg(cmd, args[0], "first participant")
			if err != nil {
				return err
			}
			b, err := positivePersonCLIArg(cmd, args[1], "second participant")
			if err != nil {
				return err
			}
			if err := validatePersonCLIParticipants(cmd, []int64{a, b}); err != nil {
				return err
			}
			ctx := cmd.Context()
			client, _, err := OpenHTTPStore(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			body := generated.IdentityLinkRequest{ParticipantA: a, ParticipantB: b}
			var result *generated.IdentityLinkResponse
			if action == "unlink" {
				resp, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.UnlinkIdentityParticipantsResp, error) {
					return api.UnlinkIdentityParticipantsWithResponse(ctx,
						&generated.UnlinkIdentityParticipantsRequestOptions{Body: &body})
				})
				if err != nil {
					return err
				}
				result = resp.JSON200
			} else {
				resp, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.LinkIdentityParticipantsResp, error) {
					return api.LinkIdentityParticipantsWithResponse(ctx,
						&generated.LinkIdentityParticipantsRequestOptions{Body: &body})
				})
				if err != nil {
					return err
				}
				result = resp.JSON200
			}
			if asJSON {
				return writeIdentityMatchesJSON(cmd.OutOrStdout(), result)
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Identity revision: %d\nCache: %s\n",
				result.IdentityRevision, result.CacheState)
			return err
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the identity revision and cache state as JSON")
	return cmd
}
