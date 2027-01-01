package vcardmap

import (
	"fmt"

	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

func NewPersonEnvelope(uid string) (vcard.ResourceEnvelope, error) {
	// The projector must own FN so scalar renames update it and a typed
	// formatted name can replace it. Rendering supplies a nameless fallback.
	raw := []byte("BEGIN:VCARD\r\nVERSION:4.0\r\nUID:" + vcard.EscapeText(uid) +
		"\r\nEND:VCARD\r\n")
	return vcard.ParseResourceEnvelope(raw)
}

// AppendParticipantContacts records the participant behind each added address
// so a later CardDAV edit cannot import it as a declared contact.
func AppendParticipantContacts(envelope vcard.ResourceEnvelope, contacts []store.CardDAVParticipantContact) (vcard.ResourceEnvelope, error) {
	edits := make([]vcard.PropertyEdit, 0, len(contacts))
	for _, contact := range contacts {
		point := store.PersonContactPoint{AddressKind: contact.Kind, OriginalValue: contact.Value, NormalizedValue: contact.Value}
		projection, ok := point.VCardProjection()
		if !ok {
			return vcard.ResourceEnvelope{}, fmt.Errorf("cannot project participant %d contact", contact.ParticipantID)
		}
		edits = append(edits, vcard.PropertyEdit{Property: vcard.Property{Name: projection.Property, RawValue: projection.Value}})
	}
	merged, err := envelope.MergeProperties(edits)
	if err != nil {
		return vcard.ResourceEnvelope{}, err
	}
	// New edits receive consecutive ordinals, regardless of tree position.
	for _, occurrence := range merged.PropertyTree {
		i := occurrence.Identity.Ordinal - envelope.NextOccurrenceOrdinal
		if i < 0 {
			continue
		}
		if i >= len(contacts) {
			return vcard.ResourceEnvelope{}, fmt.Errorf("unexpected participant contact ordinal %d", occurrence.Identity.Ordinal)
		}
		contact := contacts[i]
		field := "email_address"
		if contact.Kind == store.ContactAddressPhone {
			field = "phone_number"
		}
		merged.NativeMappings = append(merged.NativeMappings, vcard.NativeMapping{
			Identity:  occurrence.Identity,
			SourceRef: envelope.SourceRef, Table: "participants", RowID: contact.ParticipantID,
			Field: field, Kind: vcard.HandlingNative,
		})
	}
	merged.Residue = vcard.ResidueWithMappings(merged.PropertyTree, merged.NativeMappings)
	return merged, nil
}
