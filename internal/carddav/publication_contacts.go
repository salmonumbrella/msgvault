package carddav

import (
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
)

// A matching saved contact takes over from the initial observation, including
// any type or preference the user supplied. Leave unrelated card residue alone.
func redundantParticipantContacts(envelope vcard.ResourceEnvelope, points []store.PersonContactPoint) []vcard.PropertyEdit {
	observed := make(map[string]store.ContactAddressKind)
	for _, mapping := range envelope.NativeMappings {
		if mapping.Table == "participants" {
			kind := store.ContactAddressEmail
			if mapping.Field == "phone_number" {
				kind = store.ContactAddressPhone
			}
			observed[mapping.Identity.Key()] = kind
		}
	}
	if len(observed) == 0 {
		return nil
	}
	type address struct {
		kind  store.ContactAddressKind
		value string
	}
	saved := make(map[address]bool)
	for _, point := range points {
		if normalized, ok := point.NormalizedVCardAddress(); ok {
			saved[address{point.AddressKind, normalized}] = true
		}
	}
	var edits []vcard.PropertyEdit
	for _, occurrence := range envelope.PropertyTree {
		kind, ok := observed[occurrence.Identity.Key()]
		if !ok {
			continue
		}
		value, _, err := vcard.ContactPointValue(vcard.Version40, occurrence.Property)
		if err == nil && saved[address{kind, value}] {
			edits = append(edits, vcard.PropertyEdit{Identity: occurrence.Identity, Delete: true})
		}
	}
	return edits
}
