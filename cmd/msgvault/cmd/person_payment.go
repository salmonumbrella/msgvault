package cmd

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/pkg/client/generated"
)

type personPaymentCall func(ctx context.Context, client *daemonclient.Client, personID, versionID int64, input *generated.PersonPaymentInput) ([]byte, error)

func newPersonPaymentCommand() *cobra.Command {
	payment := &cobra.Command{
		Use:   "payment",
		Short: "Keep confirmed payment instructions for a person",
		Long: "Owner-only payment instructions, each citing the archived message it came from.\n" +
			"add and edit read one JSON object from standard input, never arguments.\n" +
			"Each list records a read receipt. Output is JSON.",
	}
	subcommand := func(use, short string, versionArg, readsInput bool, call personPaymentCall) *cobra.Command {
		args := 1
		if versionArg {
			args = 2
		}
		return &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(args), RunE: func(cmd *cobra.Command, args []string) error {
			personID, err := positivePersonCLIArg(cmd, args[0], personValue)
			if err != nil {
				return err
			}
			var versionID int64
			if versionArg {
				if versionID, err = positivePersonCLIArg(cmd, args[1], "Payment version"); err != nil {
					return err
				}
			}
			var input *generated.PersonPaymentInput
			if readsInput {
				input = &generated.PersonPaymentInput{}
				decoder := jsontext.NewDecoder(io.LimitReader(cmd.InOrStdin(), 64<<10), json.RejectUnknownMembers(true))
				if json.UnmarshalDecode(decoder, input) != nil || !errors.Is(json.UnmarshalDecode(decoder, &struct{}{}), io.EOF) {
					return usageErr(cmd, errors.New("standard input must hold exactly one JSON payment object"))
				}
			}
			client, closeClient, err := openPersonAgendaClient(cmd)
			if err != nil {
				return err
			}
			defer closeClient()
			response, err := call(cmd.Context(), client, personID, versionID, input)
			if err == nil {
				_, err = cmd.OutOrStdout().Write(response)
			}
			return err
		}}
	}
	payment.AddCommand(
		subcommand("list <person-id>", "List current payment instructions, then history", false, false,
			func(ctx context.Context, c *daemonclient.Client, id, _ int64, _ *generated.PersonPaymentInput) ([]byte, error) {
				return c.ListPersonPayments(ctx, id)
			}),
		subcommand("add <person-id>", "Add payment instructions from standard input", false, true,
			func(ctx context.Context, c *daemonclient.Client, id, _ int64, input *generated.PersonPaymentInput) ([]byte, error) {
				return c.AddPersonPayment(ctx, id, input)
			}),
		subcommand("edit <person-id> <version-id>", "Replace a current version with instructions from standard input", true, true,
			func(ctx context.Context, c *daemonclient.Client, id, version int64, input *generated.PersonPaymentInput) ([]byte, error) {
				return c.EditPersonPayment(ctx, id, version, input)
			}),
		subcommand("retire <person-id> <version-id>", "Retire a current version and keep it on record", true, false,
			func(ctx context.Context, c *daemonclient.Client, id, version int64, _ *generated.PersonPaymentInput) ([]byte, error) {
				return c.RetirePersonPayment(ctx, id, version)
			}),
	)
	return payment
}
