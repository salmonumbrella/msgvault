package cmd

import (
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

type resolveTargetIntent struct {
	personUID, network, account string
	json                        bool
}

func (i *resolveTargetIntent) flags(flags *pflag.FlagSet) {
	flags.StringVar(&i.personUID, "person-uid", "", "curated person UID")
	flags.StringVar(&i.network, "network", "", "lowercase network name, e.g. whatsapp")
	flags.StringVar(&i.account, "account", "", "Beeper account or display name")
	flags.BoolVar(&i.json, "json", false, "emit one JSON result")
}

func newMessageResolveTargetCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "resolve-target --person-uid UID --network NAME [--account ACCOUNT]",
		Short: "Find or open a live Beeper direct chat without sending",
		Long: `Search live Beeper contacts by the person's curated phone numbers and email
addresses. One exact match can create a direct chat without sending a message
or invitation. Owner only. Requires an enabled [[beeper.drafts]] grant.
This leaves the archive unchanged and does not authorize sending.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runDaemonCLICommandHTTPFromCobra(cmd, nil)
		},
	}
	new(resolveTargetIntent).flags(cmd.Flags())
	_ = cmd.MarkFlagRequired("person-uid")
	_ = cmd.MarkFlagRequired("network")
	return cmd
}
