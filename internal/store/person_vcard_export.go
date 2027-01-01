package store

import (
	"context"
	"slices"
)

// PersonVCardExport has no destination book, approval or imported residue.
type PersonVCardExport struct {
	Snapshot            PersonVCardSnapshot
	InitialContacts     []CardDAVParticipantContact
	DisplayNameSourceID int64
}

func (s *Store) LoadPersonVCardExportContext(ctx context.Context, id int64) (*PersonVCardExport, error) {
	var source PersonVCardExport
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		snapshot, err := s.loadPersonVCardSnapshotTx(ctx, tx, id, 0, "")
		if err != nil {
			return err
		}
		source.Snapshot = *snapshot
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(display_name_source_name_id, 0) FROM persons WHERE id = ?`, id).Scan(&source.DisplayNameSourceID); err != nil {
			return err
		}
		// Only points kept in the file can take the place of a bound address.
		saved := exportContactPoints(snapshot.Profile.ContactPoints, new(int))
		source.InitialContacts, err = s.initialCardDAVContactsTx(ctx, tx, id, saved)
		return err
	})
	if err != nil {
		return nil, err
	}
	return &source, nil
}

// FileSnapshot filters a copy, counting each withheld value once even when
// it is both sensitive and inferred. The mirrored display name is one value.
func (e PersonVCardExport) FileSnapshot() (PersonVCardSnapshot, int) {
	s := e.Snapshot
	p := &s.Profile
	omitted := 0
	p.Names = exportRows(p.Names, &omitted, func(n PersonName) Provenance {
		if n.Envelope.ID == e.DisplayNameSourceID && e.DisplayNameSourceID != 0 && provenanceIsInferred(n.Envelope.Source) {
			p.Person.DisplayName = nil
		}
		return n.Envelope.Source
	})
	p.ContactPoints = exportContactPoints(p.ContactPoints, &omitted)
	p.Addresses = exportRows(p.Addresses, &omitted, func(v PersonAddress) Provenance { return v.Envelope.Source })
	p.Dates = exportRows(p.Dates, &omitted, func(v PersonDate) Provenance { return v.Envelope.Source })
	p.Categories = exportRows(p.Categories, &omitted, func(v PersonCategory) Provenance { return v.Envelope.Source })
	p.Media = exportRows(p.Media, &omitted, func(v PersonMedia) Provenance { return v.Envelope.Source })
	s.Employments = exportRows(s.Employments, &omitted, func(v PersonVCardEmployment) Provenance { return v.Employment.Source })
	s.Relationships = exportRows(s.Relationships, &omitted, func(v PersonRelationshipView) Provenance { return v.Relationship.Source })
	s.Attributes = nil
	for _, a := range e.Snapshot.Attributes {
		if a.Definition.IsSensitive {
			omitted += len(a.Values)
			continue
		}
		a.Values = exportRows(a.Values, &omitted, func(v PersonAttributeValue) Provenance { return v.Source })
		s.Attributes = append(s.Attributes, a)
	}
	return s, omitted
}

func exportContactPoints(points []PersonContactPoint, omitted *int) []PersonContactPoint {
	return exportRows(points, omitted, func(v PersonContactPoint) Provenance { return v.Envelope.Source })
}

func exportRows[T any](rows []T, omitted *int, source func(T) Provenance) []T {
	kept := slices.DeleteFunc(slices.Clone(rows), func(row T) bool { return provenanceIsInferred(source(row)) })
	*omitted += len(rows) - len(kept)
	return kept
}
