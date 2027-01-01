package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"go.kenn.io/msgvault/internal/store/carddavrecord"
	"go.kenn.io/msgvault/internal/store/personmerge"
	"go.kenn.io/msgvault/internal/vcard"
)

// Keep the table order stable for updates and prepared queries.
var importedTables = []struct{ table, field string }{
	{personNamesTableName, "formatted"},
	{personmerge.PersonContactPointsTableName, "original_value"},
	{personAddressesTableName, "value"},
}

func importedField(table string) string {
	for _, rule := range importedTables {
		if rule.table == table {
			return rule.field
		}
	}
	return ""
}

func importedCardDAVEnvelope(card *vcard.ResourceEnvelope, occurrence vcard.PropertyOccurrence) ValueEnvelopeInput {
	id := occurrence.Identity
	return ValueEnvelopeInput{
		Source: ProvenanceCardDAVImport, SourceRef: &card.SourceRef, SourceResourceUID: &card.SourceResourceUID,
		VCard: VCardIdentity{Property: strings.ToUpper(occurrence.Property.Name), PropID: id.PropID,
			PID: id.PID, AltID: id.AltID, Group: stringPtrOrNil(id.Group)},
	}
}

func mapCardDAVImport(card *vcard.ResourceEnvelope, id vcard.PropertyIdentity, table string, rowID int64) {
	card.NativeMappings = slices.DeleteFunc(card.NativeMappings, func(m vcard.NativeMapping) bool { return m.Identity.Equal(id) })
	card.NativeMappings = append(card.NativeMappings, vcard.NativeMapping{
		Identity: id, SourceRef: card.SourceRef, Table: table, RowID: rowID, Field: importedField(table), Kind: vcard.HandlingNative,
	})
}

func (s *Store) importCardDAVAddressesTx(
	ctx context.Context, tx *loggedTx, personID int64, card *vcard.ResourceEnvelope,
	skipped map[string]bool, retired []PersonAddress, mode cardDAVRebaseMode, result *CardDAVApplyResult,
) (bool, error) {
	details, unread, err := vcard.ReadCardDetails(card.RenderMetadata.StoredVersion, card.PropertyTree)
	if result != nil {
		result.UnreadAddresses += len(unread)
	} else if len(unread) > 0 {
		slog.Warn("unread CardDAV properties", "property", "ADR", "count", len(unread))
	}
	if err != nil || len(details) == 0 {
		return false, err
	}
	rows, err := s.listPersonAddressesTx(ctx, tx, personID, mode == cardDAVRebaseAcceptRemote)
	if err != nil {
		return false, err
	}
	var seen []vcard.PostalAddress
	for _, row := range rows {
		// Profile removal sets both timestamps. Sync sets only
		// superseded_at so another book can supply the same address.
		if !row.Envelope.IsCurrent() && (row.Envelope.Source != ProvenanceCardDAVImport || row.Envelope.ActiveUntil == nil) {
			continue
		}
		if row.AddressKind != PersonAddressPostal {
			continue
		}
		parts, label, err := row.postalVCardValue()
		if err != nil {
			continue
		}
		address := row.PostalAddress()
		copy(address.Parts[:], parts)
		address.Label = derefString(label)
		seen = append(seen, address)
	}
	before := len(seen)
	for _, detail := range details {
		id := detail.Occurrence.Identity
		a := detail.Address
		if skipped[id.Key()] || slices.ContainsFunc(seen, a.Same) {
			continue
		}
		if retired != nil && !slices.ContainsFunc(retired, func(row PersonAddress) bool { return a.Same(row.PostalAddress()) }) {
			continue
		}
		p := a.Parts
		input := PersonAddressInput{
			AddressKind: PersonAddressPostal, Envelope: importedCardDAVEnvelope(card, detail.Occurrence),
			PostOfficeBox: stringPtrOrNil(p[0]), ExtendedAddress: stringPtrOrNil(p[1]), StreetAddress: stringPtrOrNil(p[2]),
			Locality: stringPtrOrNil(p[3]), Region: stringPtrOrNil(p[4]), PostalCode: stringPtrOrNil(p[5]), CountryName: stringPtrOrNil(p[6]),
			ExtendedComponents: stringPtrOrNil(a.ExtendedComponents), CountryCode: stringPtrOrNil(a.CountryCode),
			Label: stringPtrOrNil(a.Label), GeoURI: stringPtrOrNil(a.Geo), Timezone: stringPtrOrNil(a.Timezone),
			OriginalValue: vcard.JoinStructuredText(p[:]),
		}
		// The mapping retains the line identity even when a provider reuses a PROP-ID.
		input.Envelope.VCard.PropID = nil
		if a.ExtendedComponents == "" && allVCardComponentsBlank(p[:]) {
			input.FreeText, input.OriginalValue = input.Label, ";;;;;;"
		}
		row, err := s.addPersonAddressTx(ctx, tx, personID, input)
		if err != nil {
			return false, err
		}
		seen = append(seen, *a)
		mapCardDAVImport(card, id, personAddressesTableName, row.Envelope.ID)
	}
	return len(seen) > before, nil
}

func (s *Store) backfillCardDAVAddresses(ctx context.Context) error {
	return s.withTxContext(ctx, func(tx *loggedTx) error {
		return s.fillCardDAVAddressesTx(ctx, tx, 0, nil, nil)
	})
}

// A retired row may have stood in for an equal line in another book.
// Read saved cards in resource order so the first remaining copy wins.
func (s *Store) fillCardDAVAddressesTx(ctx context.Context, tx *loggedTx, bookID int64, source *carddavrecord.Resource, retired []PersonAddress) error {
	query := `SELECT r.id, r.address_book_id, r.person_id, r.href, r.local_hash
		FROM carddav_resources r JOIN carddav_address_books b ON b.id = r.address_book_id
		WHERE b.is_subscribed AND r.mapping_status = 'mapped' AND r.person_id IS NOT NULL`
	var args []any
	if bookID != 0 {
		query += " AND r.address_book_id = ?"
		args = append(args, bookID)
	}
	if source != nil {
		query += " AND r.person_id = ? AND r.id <> ?"
		args = append(args, *source.PersonID, source.ID)
	} else {
		query += `
		AND NOT EXISTS (SELECT 1 FROM carddav_conflicts c WHERE c.address_book_id = r.address_book_id
			AND c.href = r.href AND c.status = 'unresolved')
		AND NOT EXISTS (SELECT 1 FROM carddav_publications p WHERE p.person_id = r.person_id
			AND p.address_book_id = r.address_book_id AND p.href = r.href AND p.pending_operation IS NOT NULL)`
	}
	var r carddavrecord.Resource
	var personID int64
	for {
		err := tx.QueryRowContext(ctx, query+" AND r.id > ? ORDER BY r.id LIMIT 1", append(args, r.ID)...).
			Scan(&r.ID, &r.AddressBookID, &personID, &r.Href, &r.LocalHash)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.fillSavedCardAddressesTx(ctx, tx, personID, &r, retired); err != nil {
			return err
		}
	}
}

func (s *Store) fillSavedCardAddressesTx(ctx context.Context, tx *loggedTx, personID int64, resource *carddavrecord.Resource, retired []PersonAddress) error {
	bookID, href := resource.AddressBookID, resource.Href
	card, err := s.findVCardResourceEnvelopeTx(ctx, tx, fmt.Sprintf("carddav:%d", bookID), href)
	if errors.Is(err, ErrVCardResourceNotFound) || errors.Is(err, ErrVCardResourceInvalid) {
		slog.Warn("skipping unreadable CardDAV envelope", "resource_id", resource.ID)
		return nil
	}
	if err != nil {
		return err
	}
	skipped := make(map[string]bool)
	for _, m := range card.NativeMappings {
		skipped[m.Identity.Key()] = true
	}
	if !slices.ContainsFunc(card.PropertyTree, func(o vcard.PropertyOccurrence) bool {
		return strings.EqualFold(o.Property.Name, "ADR") && !skipped[o.Identity.Key()]
	}) {
		return nil
	}
	before, err := s.loadPersonVCardSnapshotTx(ctx, tx, personID, bookID, href)
	if err != nil {
		return err
	}
	clean, err := s.cleanCardDAVResourcesTx(ctx, tx, resource.ID, personID)
	if err != nil {
		return err
	}
	if resource.LocalHash == before.Fingerprint {
		clean = append(clean, resource.ID)
	}
	added, err := s.importCardDAVAddressesTx(ctx, tx, personID, &card.ResourceEnvelope, skipped, retired, cardDAVRebaseSync, nil)
	if err != nil || !added {
		return err
	}
	card.Residue = vcard.ResidueWithMappings(card.PropertyTree, card.NativeMappings)
	if err := s.putCardDAVPreparedEnvelopeTx(ctx, tx, bookID, personID, href, card.ResourceEnvelope); err != nil {
		return err
	}
	return s.finishCardDAVAddressChangeTx(ctx, tx, personID, clean)
}

// Keep other cards clean only if they matched the person before this change.
func (s *Store) finishCardDAVAddressChangeTx(ctx context.Context, tx *loggedTx, personID int64, clean []int64) error {
	if err := s.advanceCardDAVAutomaticBindingBaselineTx(ctx, tx, personID); err != nil {
		return err
	}
	if err := s.bumpPersonRevisionsTx(ctx, tx, personID); err != nil {
		return err
	}
	return s.refreshCardDAVLocalHashesTx(ctx, tx, clean)
}
