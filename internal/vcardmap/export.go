package vcardmap

import (
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

// RenderPersonVCard returns no bytes for a person without a usable name.
func RenderPersonVCard(source store.PersonVCardExport) ([]byte, int, error) {
	snapshot, omitted := source.FileSnapshot()
	envelope, err := NewPersonEnvelope(snapshot.Profile.Person.VCardUID)
	if err != nil {
		return nil, 0, err
	}
	card, err := ProjectPersonEnvelope(snapshot, envelope)
	if err != nil {
		return nil, 0, err
	}
	if len(source.InitialContacts) > 0 {
		card, err = AppendParticipantContacts(card, source.InitialContacts)
		if err != nil {
			return nil, 0, err
		}
		card, err = card.PrepareCanonicalRender()
		if err != nil {
			return nil, 0, err
		}
	}
	for _, occurrence := range card.PropertyTree {
		if occurrence.GeneratedFullName && occurrence.Property.RawValue == vcard.UnnamedContact {
			return nil, omitted, nil
		}
	}
	return card.StoredBody, omitted, nil
}
