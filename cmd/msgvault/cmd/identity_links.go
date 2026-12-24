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

Use two distinct positive participant IDs. If one group belongs to a saved
person, linking adds any unassigned participants in the combined group to
that person. Linking cannot merge two saved profiles.

Unlinking removes a direct link and preserves saved person membership.
If the group splits, msgvault rejects previously accepted matches between
participants on opposite sides of the split.
Without a direct link, unlink succeeds without changes, even if the two
participants are connected indirectly.

A stale cache means the change committed but analytics may lag.`,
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
			if a == b {
				return usageErr(cmd, fmt.Errorf("duplicate participant ID %d", a))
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
			if err != nil {
				return fmt.Errorf("write identity %s result: %w", action, err)
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "Print the identity revision and cache state as JSON")
	return cmd
}
