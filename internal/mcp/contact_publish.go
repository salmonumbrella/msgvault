package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"go.kenn.io/msgvault/internal/apiimport"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
	"go.kenn.io/msgvault/pkg/client/generated"
)

const ToolCreateAndPublishContact = "create_and_publish_contact"

// ContactIdentityReader must include all CardDAV bindings for this person.
type ContactIdentityReader interface {
	GetPersonIdentity(ctx context.Context, personID int64) (*store.Person, error)
}

func createAndPublishContactDefinition() toolDefinition {
	d := writeDefinition(ToolCreateAndPublishContact,
		"Create a new person and publish only the supplied name and mobile number to the owner's configured CardDAV book without further confirmation. Use only for an explicit request to publish. Numbers already known to the archive are refused. Sync recent device changes first to avoid duplicates. If publication fails the saved person remains local for review.",
		closedObject(map[string]*jsonschema.Schema{"name": stringSchema("Full name"), "phone": stringSchema("International mobile number starting with + and country code. No extensions or optional (0) prefix.")}, "name", "phone"),
		outputSchemaFor[generated.CardDAVPublicationResponse](), (*handlers).createAndPublishContact)
	d.annotations.OpenWorldHint = new(true)
	d.security = toolSecurityPublishContact
	d.availability = func(c catalogCapabilities) bool { return c.personCreate && c.personCardDAV && c.contactIdentity }
	return d
}

func (h *handlers) createAndPublishContact(ctx context.Context, req toolRequest) (*toolResult, error) {
	args := req.GetArguments()
	name, _ := args["name"].(string)
	phone, _ := args["phone"].(string)
	name, phone = strings.TrimSpace(name), strings.TrimSpace(phone)
	// Archive imports can infer a country or discard non-dial characters.
	// A standing publication grant must preserve every supplied digit.
	number, err := apiimport.NormalizePhone("phone", phone)
	if err != nil {
		return toolErrorResult(err.Error()), nil
	}
	if !strings.HasPrefix(phone, "+") || strings.Contains(phone, "(0)") {
		return toolErrorResult("Use an international mobile number starting with + and country code, without extensions or optional (0)."), nil
	}
	input := store.PersonCreateInput{Name: name, Phones: []store.PersonCreateContact{{Type: "cell", Value: phone}}, Source: store.ProvenanceEnrichment}
	person, err := h.personCreator.CreatePerson(ctx, input)
	if err != nil {
		if personCreateRefusal(err) {
			return toolErrorResult(err.Error()), nil
		}
		return toolErrorResult("Could not verify creation. Check Directory before retrying."), nil
	}
	if person == nil || person.ID <= 0 {
		return toolErrorResult("Missing created person ID. Check Directory before retrying."), nil
	}
	id := person.ID
	failed := func() (*toolResult, error) {
		return toolErrorResult(fmt.Sprintf("Saved person %d. Publication could not be verified. Check CardDAV status and review this person before publishing again.", id)), nil
	}
	if person.VCardUID == "" || person.Revision <= 0 || person.Ensure != nil || len(person.ParticipantIDs) != 0 || len(person.CardDAVBindings) != 0 {
		return failed()
	}
	preview, err := h.personCardDAV.PreviewCardDAVPublication(ctx, id)
	if err != nil || preview == nil || preview.PersonID != id || preview.AddressBook.ID != h.contactBookID ||
		preview.Kind != generated.CardDAVPublicationPreviewResponseKindCurrent || !preview.ReviewRequired || preview.ConflictID != nil || preview.ApprovalToken == "" ||
		!matchesNewContact(preview.Vcard, person.VCardUID, name, number) {
		return failed()
	}

	// A current preview may target an existing remote card. Read the bindings
	// after preview. Approval rechecks the preview's mapping, book and content.
	current, err := h.contactIdentity.GetPersonIdentity(ctx, id)
	if err != nil || current == nil || current.ID != id || current.VCardUID != person.VCardUID || current.Revision != person.Revision ||
		len(current.ParticipantIDs) != 0 || len(current.CardDAVBindings) != 0 {
		return failed()
	}
	publication, err := h.personCardDAV.ApproveCardDAVPublication(ctx, id, preview.ApprovalToken)
	if err != nil || publication == nil || publication.PersonID != id || publication.AddressBook == nil || publication.AddressBook.ID != h.contactBookID {
		return failed()
	}
	return jsonResult(publication)
}

// Match the entire card. A preview token authorizes every field in the
// document, including any inferred data that raced the initial create.
func matchesNewContact(body, uid, name, phone string) bool {
	doc, err := vcard.Decode(strings.NewReader(body))
	if err != nil || len(doc.Cards) != 1 {
		return false
	}
	card := doc.Cards[0]
	if len(card.Properties) != 4 {
		return false
	}
	for _, key := range []string{"VERSION", "UID", "FN", "TEL"} {
		fields := card.PropertiesNamed(key)
		if len(fields) != 1 || fields[0].Group != "" {
			return false
		}
		f := fields[0]
		if key != "TEL" && len(f.Parameters) != 0 {
			return false
		}
		switch key {
		case "VERSION":
			if f.RawValue != "3.0" {
				return false
			}
		case "UID":
			if f.RawValue != uid {
				return false
			}
		case "FN":
			if f.RawValue != vcard.EscapeText(name) {
				return false
			}
		case "TEL":
			if f.RawValue != phone || len(f.Parameters) != 1 {
				return false
			}
			typ := f.Parameters[0]
			if typ.Name != "TYPE" || typ.Bare || len(typ.Values) != 1 || typ.Values[0].Decoded != "cell" {
				return false
			}
		}
	}
	return true
}
