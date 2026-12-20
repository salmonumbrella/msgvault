package cmd

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func newPersonPaymentCmd() *cobra.Command {
	payment := &cobra.Command{Use: "payment", Short: "Manage confirmed payment instructions and audited history"}
	for _, leaf := range []struct {
		use, short string
		args       int
	}{
		{"list <person-id>", "Print full payment history as JSON and record a read receipt", 1},
		{"add <person-id>", "Confirm a payment method from JSON on stdin", 1},
		{"edit <person-id> <version-id>", "Replace a current version from complete JSON on stdin", 2},
		{"retire <person-id> <version-id>", "Retire a current version", 2},
	} {
		payment.AddCommand(&cobra.Command{Use: leaf.use, Short: leaf.short, Args: cobra.ExactArgs(leaf.args), RunE: runPersonPayment})
	}
	return payment
}

func runPersonPayment(cmd *cobra.Command, args []string) error {
	personID, err := positivePersonCLIArg(cmd, args[0], personValue)
	if err != nil {
		return err
	}
	var versionID int64
	if len(args) == 2 {
		versionID, err = positivePersonCLIArg(cmd, args[1], "version")
		if err != nil {
			return err
		}
	}
	var input generated.PersonPaymentInput
	if cmd.Name() == "add" || cmd.Name() == "edit" {
		if err := json.UnmarshalRead(cmd.InOrStdin(), &input, json.RejectUnknownMembers(true)); err != nil {
			return usageErr(cmd, errors.New("expected one payment JSON object on stdin"))
		}
	}
	ctx := cmd.Context()
	client, _, err := OpenHTTPStore(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()
	var result any
	switch cmd.Name() {
	case "list":
		result, err = client.ListPersonPayments(ctx, personID)
	case "add":
		result, err = client.AddPersonPayment(ctx, personID, input)
	case "edit":
		result, err = client.EditPersonPayment(ctx, personID, versionID, input)
	case "retire":
		result, err = client.RetirePersonPayment(ctx, personID, versionID)
	}
	if err != nil {
		return err
	}
	return json.MarshalEncode(jsontext.NewEncoder(cmd.OutOrStdout()), result, json.Deterministic(true))
}
