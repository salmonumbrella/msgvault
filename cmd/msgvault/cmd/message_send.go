package cmd

import "github.com/spf13/cobra"

func newMessageSendCommand() *cobra.Command {
	command := &cobra.Command{
		Use:   "send",
		Short: "Send text and/or one file to an archived Beeper chat",
		Long: `Send text, one local file, or both to an archived Beeper direct chat.

The source needs an enabled [[beeper.drafts]] grant, and the chat must be an
archive-verified direct route to one person whose person-wide delivery policy
is send_allowed ('msgvault person set-delivery-policy <person-uid> send_allowed
--person-all-routes'). Every other chat is refused with draft_required before
Beeper is contacted. Text with draft lint errors is refused.

To send a saved draft, give --draft-id and --revision instead of chat and content.
Delegated sends require message.send and an explicit Beeper sender. Supply a
unique --operation-id for every delegated or draft send. Reuse it to check
the outcome of the same request without another post.

Owners can read a receipt with --status-only and --operation-id without
the original file. After checking an uncertain delivery in Beeper, record
--reconcile sent or --reconcile not-sent. Neither command posts a message.

Each send is posted once and never retried. On remote_unknown, read the chat
before sending again. --file reads a file on the daemon host and needs the local
daemon. The sent message reaches the archive on the next Beeper sync.`,
		Example: "  msgvault message send --source-id 42 --to '!room:beeper.local' --body 'On my way'\n" +
			"  msgvault message send --source-id 42 --to '!room:beeper.local' --file ./photo.jpg --json",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.Flags().Changed("file") {
				return runDaemonCLICommandHTTPFromCobraWithLocalFiles(cmd, nil)
			}
			return runDaemonCLICommandHTTPFromCobra(cmd, nil)
		},
	}
	command.Flags().Bool("status-only", false, "owner only: read an operation without posting")
	command.Flags().String("reconcile", "", "owner only: record a checked outcome (sent or not-sent)")
	command.Flags().String("operation-id", "", "unique ID to record and replay this operation")
	command.Flags().String("draft-id", "", "managed Beeper draft to send")
	command.Flags().Int64("revision", 0, "exact saved draft revision")
	command.Flags().String("account", "", "source account or display name")
	command.Flags().Int64("source-id", 0, "exact source ID")
	command.Flags().String("to", "", "archived Beeper chat ID")
	command.Flags().String("body", "", "message text")
	command.Flags().String("file", "", "one local file to attach")
	command.Flags().Int64("reply-to", 0, "archived message ID in this chat to reply to")
	command.Flags().Bool("json", false, "emit one JSON result")
	return command
}
