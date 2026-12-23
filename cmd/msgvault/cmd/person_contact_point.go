package cmd

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textutil"
	apiclient "go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func newPersonContactPointCommand() *cobra.Command {
	root := &cobra.Command{Use: "contact-point", Short: "Edit a saved person's emails, phones and postal addresses"}
	for _, action := range []string{"add", "remove"} {
		var emails, phones []string
		var address string
		var asJSON bool
		command := &cobra.Command{Use: action + " <person-id>", Args: cobra.ExactArgs(1), Short: "Edit saved contacts without changing linked participants"}
		suffix := ""
		if action == "add" {
			suffix = " with optional :type"
		}
		flags := command.Flags()
		flags.StringArrayVar(&emails, "email", nil, "Email address"+suffix+" (repeatable)")
		flags.StringArrayVar(&phones, "phone", nil, "Phone number"+suffix+" (repeatable)")
		flags.StringVar(&address, "address", "", "Postal address (exact text for removal)")
		flags.BoolVar(&asJSON, flagJSON, false, "Output the updated profile as JSON")
		command.RunE = func(cmd *cobra.Command, args []string) error {
			id, err := positivePersonCLIArg(cmd, args[0], "person")
			if err != nil {
				return err
			}
			address = strings.TrimSpace(address)
			if len(emails)+len(phones) == 0 && address == "" {
				return usageErr(cmd, fmt.Errorf("provide --email, --phone or --address"))
			}
			input := store.PersonCreateInput{Address: address}
			if action == "add" {
				input.Emails = parsePersonCreateContacts(emails)
				input.Phones = parsePersonCreateContacts(phones)
				if err := store.ValidatePersonDetails(input); err != nil {
					return usageErr(cmd, err)
				}
			} else {
				for _, v := range emails {
					input.Emails = append(input.Emails, store.PersonCreateContact{Value: v})
				}
				for _, v := range phones {
					input.Phones = append(input.Phones, store.PersonCreateContact{Value: v})
				}
			}
			client, _, err := OpenHTTPStore(cmd.Context())
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()
			read, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.GetPersonStructuredProfileResp, error) {
				return api.GetPersonStructuredProfileWithResponse(cmd.Context(), &generated.GetPersonStructuredProfileRequestOptions{
					PathParams: &generated.GetPersonStructuredProfilePath{ID: id},
				})
			})
			if err != nil {
				return err
			}
			profile := read.JSON200
			if profile == nil {
				return fmt.Errorf("person profile response was empty")
			}
			patch, lines, err := personContactPatch(profile, input, action == "remove")
			if err != nil {
				return err
			}
			result, err := daemonclient.APIResponse(client, func(api *apiclient.Client) (*generated.PatchPersonStructuredProfileResp, error) {
				return api.PatchPersonStructuredProfileWithResponse(cmd.Context(), &generated.PatchPersonStructuredProfileRequestOptions{
					PathParams: &generated.PatchPersonStructuredProfilePath{ID: id},
					Header:     &generated.PatchPersonStructuredProfileHeaders{IfMatch: personCLIETag(id, profile.Person.Revision)},
					Body:       &patch,
				})
			})
			if err != nil {
				return err
			}
			if result.JSON200 == nil {
				return fmt.Errorf("updated person profile response was empty")
			}
			if asJSON {
				return json.MarshalEncode(jsontext.NewEncoder(cmd.OutOrStdout()), result.JSON200)
			}
			for _, line := range lines {
				if _, err := fmt.Fprintln(cmd.OutOrStdout(), line); err != nil {
					return err
				}
			}
			return nil
		}
		root.AddCommand(command)
	}
	return root
}

func personContactPatch(profile *generated.StructuredPersonProfile, input store.PersonCreateInput, remove bool) (generated.PersonProfilePatchRequest, []string, error) {
	var patch generated.PersonProfilePatchRequest
	var lines []string
	report := func(kind, value string) {
		verb, prep := "Added", "to"
		if remove {
			verb, prep = "Removed", "from"
		}
		lines = append(lines, fmt.Sprintf("%s %s %s %s person %d", verb, kind, textutil.SanitizeTerminal(value), prep, profile.Person.ID))
	}
	envelope := generated.ValueEnvelopeInput{Source: string(store.ProvenanceUser)}
	for _, group := range []struct {
		kind   store.ContactAddressKind
		values []store.PersonCreateContact
	}{{store.ContactAddressEmail, input.Emails}, {store.ContactAddressPhone, input.Phones}} {
		for _, v := range group.values {
			if patch.ContactPoints == nil {
				patch.ContactPoints = &generated.PersonContactPointPatchRequest{}
			}
			points := patch.ContactPoints
			value := strings.TrimSpace(v.Value)
			if err := checkPersonContact(points, profile.ContactPoints, group.kind, value, remove); err != nil {
				return patch, nil, err
			}
			if !remove {
				point := generated.PersonContactPointInputRequest{AddressKind: string(group.kind), OriginalValue: value, Envelope: envelope}
				if v.Type = strings.TrimSpace(v.Type); v.Type != "" {
					point.Envelope.TypeTokens = []string{v.Type}
				}
				points.Add = append(points.Add, point)
			}
			report(string(group.kind), value)
		}
	}
	if address := input.Address; address != "" {
		addresses, err := personAddressPatch(profile.Addresses, address, envelope, remove)
		if err != nil {
			return patch, nil, err
		}
		patch.Addresses = addresses
		report("address", address)
	}
	return patch, lines, nil
}

// personAddressPatch refuses a removal whose text matches several saved
// addresses, such as one street line in two cities.
func personAddressPatch(saved []generated.PersonAddress, address string, envelope generated.ValueEnvelopeInput, remove bool) (*generated.PersonAddressPatchRequest, error) {
	addresses := &generated.PersonAddressPatchRequest{}
	var current, matches []string
	for _, entry := range saved {
		if entry.AddressKind != string(store.PersonAddressPostal) {
			continue
		}
		current = append(current, entry.OriginalValue)
		if strings.TrimSpace(entry.OriginalValue) == address {
			if !remove {
				return nil, fmt.Errorf("address %q already saved", address)
			}
			addresses.Supersede = append(addresses.Supersede, entry.Envelope.ID)
			matches = append(matches, describePersonAddress(entry))
		}
	}
	if !remove {
		addresses.Add = []generated.PersonAddressInputRequest{{AddressKind: string(store.PersonAddressPostal), OriginalValue: &address, StreetAddress: &address, Envelope: envelope}}
		return addresses, nil
	}
	if len(matches) == 0 {
		return nil, fmt.Errorf("address %q not found. Current values: %q", address, current)
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("address %q matches %d saved addresses, nothing changed: %s", address, len(matches), strings.Join(matches, "; "))
	}
	return addresses, nil
}

func describePersonAddress(address generated.PersonAddress) string {
	parts := []string{fmt.Sprintf("ID %d", address.Envelope.ID)}
	for _, part := range []struct {
		name  string
		value *string
	}{
		{"PO box", address.PostOfficeBox},
		{"extended", address.ExtendedAddress},
		{"street", address.StreetAddress},
		{"city", address.Locality},
		{"region", address.Region},
		{"postcode", address.PostalCode},
		{"country", address.CountryName},
		{"country code", address.CountryCode},
	} {
		if part.value != nil && *part.value != "" {
			parts = append(parts, fmt.Sprintf("%s %q", part.name, *part.value))
		}
	}
	return strings.Join(parts, ", ")
}

func checkPersonContact(points *generated.PersonContactPointPatchRequest, contacts []generated.PersonContactPoint, kind store.ContactAddressKind, value string, remove bool) error {
	want, err := store.NormalizeServiceValue(nil, kind, value)
	if err != nil {
		return err
	}
	var current []string
	found := false
	for _, saved := range contacts {
		if saved.AddressKind != string(kind) {
			continue
		}
		point := store.PersonContactPoint{AddressKind: kind, OriginalValue: saved.OriginalValue, URI: saved.URI}
		key, ok := point.NormalizedVCardAddress()
		if !ok {
			continue
		}
		current = append(current, key)
		if key == want {
			if !remove {
				return fmt.Errorf("%s %q already saved", kind, value)
			}
			found = true
			if !slices.Contains(points.Supersede, saved.Envelope.ID) {
				points.Supersede = append(points.Supersede, saved.Envelope.ID)
			}
		}
	}
	if remove && !found {
		return fmt.Errorf("%s %q not found. Current values: %q", kind, value, current)
	}
	return nil
}
