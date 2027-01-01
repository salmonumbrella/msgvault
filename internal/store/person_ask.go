package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// AskProfile includes owner-only text. Never send it to an embedding provider.
type AskProfile struct {
	Summary               DirectoryPersonSummary
	Names, Emails, Phones []string
	Fields                []AskField
}

type AskField struct{ Field, Label, Text, City string }

func (p *AskProfile) addAddress(text, locality string) {
	if text = strings.Join(strings.Fields(text), " "); text != "" {
		p.Fields = append(p.Fields, AskField{Field: "place", Label: "Address", Text: text, City: strings.Join(strings.Fields(locality), " ")})
	}
}

func (p *AskProfile) add(field, label, value string) {
	value = strings.Join(strings.Fields(value), " ")
	if value == "" {
		return
	}
	switch field {
	case "name":
		if !slices.Contains(p.Names, value) {
			p.Names = append(p.Names, value)
		}
	case "email":
		if !slices.Contains(p.Emails, value) {
			p.Emails = append(p.Emails, value)
		}
	case "phone":
		if !slices.Contains(p.Phones, value) {
			p.Phones = append(p.Phones, value)
		}
	default:
		f := AskField{Field: field, Label: label, Text: value}
		if field == "place" {
			// Location details and work locations use "City, Region".
			f.City, _, _ = strings.Cut(value, ",")
		}
		p.Fields = append(p.Fields, f)
	}
}

// ListAskProfilesContext reads all curated people in Directory name order.
func (s *Store) ListAskProfilesContext(ctx context.Context, now time.Time) ([]AskProfile, error) {
	var profiles []AskProfile
	err := s.withFreshDirectorySnapshotContext(ctx, func(tx *loggedTx) error {
		query := normalizedDirectoryPeopleQuery{all: true, sort: DirectoryPeopleSortName, limit: maxDirectoryFirstRawCandidateChunkSize}
		candidates, err := s.selectDirectoryPeopleTx(ctx, tx, query, nil)
		if err != nil {
			return err
		}
		if err = s.hydrateDirectorySummariesTx(ctx, tx, candidates, now); err != nil {
			return err
		}
		profiles = make([]AskProfile, len(candidates))
		byID := make(map[int64]*AskProfile, len(candidates))
		for i, c := range candidates {
			p := &profiles[i]
			byID[c.summary.ID] = p
			p.Summary = c.summary
			p.add("name", "Name", derefString(c.summary.DisplayName))
			for _, org := range c.summary.Organizations {
				p.add("organization", "Organization", org)
			}
			for _, category := range c.summary.Categories {
				p.add("category", "Category", category)
			}
		}
		if len(profiles) == 0 {
			return nil
		}
		return s.loadAskFieldsTx(ctx, tx, byID)
	})
	if err != nil {
		return nil, fmt.Errorf("read people for Ask: %w", err)
	}
	return profiles, nil
}

func (s *Store) loadAskFieldsTx(ctx context.Context, tx *loggedTx, byID map[int64]*AskProfile) error {
	addresses, err := queryProfileRowsTx(ctx, tx, personAddressSelect+`
 WHERE address_kind='postal' AND active_until IS NULL AND superseded_at IS NULL ORDER BY id`, scanPersonAddress)
	if err != nil {
		return err
	}
	for _, a := range addresses {
		var parts []string
		for _, part := range []*string{a.PostOfficeBox, a.ExtendedAddress, a.StreetAddress, a.Locality, a.Region, a.CountryName, a.PostalCode} {
			if v := strings.TrimSpace(derefString(part)); v != "" {
				parts = append(parts, v)
			}
		}
		line := strings.Join(parts, ", ")
		free := derefString(a.FreeText)
		if line == "" && free == "" {
			line = a.OriginalValue
		}
		if p := byID[a.PersonID]; p != nil {
			p.addAddress(line, derefString(a.Locality))
			p.addAddress(free, "")
		}
	}
	var linked cardDAVParticipantHolders
	if err := linked.load(ctx, tx); err != nil {
		return err
	}
	for address, ids := range linked.people {
		for _, id := range ids {
			if p := byID[id]; p != nil {
				p.add(string(address.kind), "", address.value)
			}
		}
	}
	for _, p := range byID {
		slices.Sort(p.Emails)
		slices.Sort(p.Phones)
	}
	if err := s.loadAskAttributesTx(ctx, tx, byID); err != nil {
		return err
	}
	current := s.dialect.BoolTrueExpr("is_current")
	rows, err := tx.QueryContext(ctx, `
 WITH names AS (SELECT person_id, formatted, original_value, given_name, additional_names, family_name
 FROM person_names WHERE active_until IS NULL AND superseded_at IS NULL)
 SELECT person_id, 'name' AS kind, 'Name' AS label, original_value AS value FROM names
 UNION ALL SELECT person_id, 'name', 'Name', formatted FROM names WHERE formatted IS NOT NULL
 UNION ALL SELECT person_id, 'name', 'Name', concat_ws(' ', given_name, additional_names, family_name) FROM names
 UNION ALL SELECT person_id, address_kind, '', normalized_value FROM person_contact_points
 WHERE address_kind IN ('email','phone') AND active_until IS NULL AND superseded_at IS NULL
 UNION ALL SELECT person_id, 'title', 'Title', title FROM employments WHERE title IS NOT NULL AND `+current+`
 UNION ALL SELECT person_id, 'title', 'Role', role FROM employments WHERE role IS NOT NULL AND `+current+`
 UNION ALL SELECT person_id, 'place', 'Work location', location FROM employments WHERE location IS NOT NULL AND `+current+`
 UNION ALL SELECT source_person_id, 'related', 'Related person', p.display_name
 FROM person_relationships r JOIN persons p ON p.id=r.target_person_id
 WHERE r.end_year IS NULL AND p.display_name IS NOT NULL
 UNION ALL SELECT target_person_id, 'related', 'Related person', p.display_name
 FROM person_relationships r JOIN persons p ON p.id=r.source_person_id
 WHERE r.end_year IS NULL AND p.display_name IS NOT NULL
 UNION ALL SELECT person_id, 'related', 'Related person', raw_related_value
 FROM person_relationship_reviews WHERE status=? AND value_kind=? AND matched_person_id IS NULL
 UNION ALL SELECT person_id, 'website', 'Website', original_value FROM person_contact_points
 WHERE address_kind='url' AND active_until IS NULL AND superseded_at IS NULL
 UNION ALL SELECT person_id, 'chat', 'Chat name', original_value FROM person_contact_points
 WHERE address_kind IN ('username','impp','social') AND active_until IS NULL AND superseded_at IS NULL
 UNION ALL SELECT pp.person_id, 'chat', 'Chat name', o.original_value FROM person_participants pp
 JOIN participant_contact_observations o ON o.participant_id=pp.participant_id
 WHERE o.address_kind IN ('username','impp','social') AND o.active_until IS NULL AND o.superseded_at IS NULL
 AND `+FullObservationWhere("o")+`
 UNION ALL SELECT pp.person_id, 'chat', 'Chat name', i.identifier_value FROM person_participants pp
 JOIN participant_identifiers i ON i.participant_id=pp.participant_id
 WHERE i.identifier_type IN ('reddit','github','matrix','weechat','imessage') AND `+s.fullParticipantIdentifierWhere("i")+`
 ORDER BY 1,2,3,4`, RelationshipReviewPending, RelatedValueKindText)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var kind, label, value string
		if err := rows.Scan(&id, &kind, &label, &value); err != nil {
			return err
		}
		if p := byID[id]; p != nil {
			p.add(kind, label, value)
		}
	}
	return rows.Err()
}

func (s *Store) loadAskAttributesTx(ctx context.Context, tx *loggedTx, byID map[int64]*AskProfile) error {
	defs, err := s.listAttributeDefinitionsContext(ctx, tx, AttributeDefinitionFilter{ObjectType: AttributeObjectPerson})
	if err != nil {
		return err
	}
	byDefinition := make(map[int64]AttributeDefinition, len(defs))
	for _, d := range defs {
		byDefinition[d.ID] = d
	}
	values, err := queryProfileRowsTx(ctx, tx, `SELECT `+personAttributeValueColumns+`
 FROM person_attribute_values v JOIN attribute_definitions d ON d.id=v.definition_id
 WHERE v.active_until IS NULL AND v.superseded_at IS NULL
 AND d.object_type='person' AND `+s.dialect.BoolTrueExpr("d.is_active")+`
 AND d.universal_id<>? AND (d.universal_id IN (?,?) OR
 (`+s.dialect.BoolTrueExpr("d.is_searchable")+` AND NOT (`+s.dialect.BoolTrueExpr("d.is_sensitive")+`)))
 ORDER BY v.person_id,d.label,v.ordinal`, scanPersonAttributeValue,
		AttributeUniversalIDBirthplace, AttributeUniversalIDNotes, AttributeUniversalIDHowWeMet)
	if err != nil {
		return err
	}
	for _, v := range values {
		p := byID[v.PersonID]
		if p == nil {
			continue
		}
		d := byDefinition[v.DefinitionID]
		kind := "attribute"
		switch d.UniversalID {
		case AttributeUniversalIDLocation:
			kind = "place"
		case AttributeUniversalIDNotes, AttributeUniversalIDHowWeMet:
			kind = "note"
		}
		text, err := askAttributeText(v.Value, byID)
		if err != nil {
			return err
		}
		p.add(kind, d.Label, text)
		if d.Options != nil {
			for _, choice := range d.Options.Choices {
				if choice.Value == text && choice.Label != text {
					p.add(kind, d.Label, choice.Label)
				}
			}
		}
	}
	return nil
}

func askAttributeText(value AttributeValue, byID map[int64]*AskProfile) (string, error) {
	if value.Type == AttributeValueRecordReference {
		if value.RecordID == nil || byID[*value.RecordID] == nil {
			return "", nil
		}
		return derefString(byID[*value.RecordID].Summary.DisplayName), nil
	}
	if attributeValueTypeHasCanonicalString(value.Type) {
		return value.CanonicalString()
	}
	return renderPersonSemanticAttribute(value)
}
