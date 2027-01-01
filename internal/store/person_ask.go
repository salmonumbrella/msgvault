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

type AskField struct{ Field, Label, Text string }

func (p *AskProfile) add(field, label, value string) {
	value = strings.TrimSpace(value)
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
		p.Fields = append(p.Fields, AskField{field, label, value})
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
		for _, part := range []*string{a.StreetAddress, a.Locality, a.Region, a.CountryName} {
			if v := strings.TrimSpace(derefString(part)); v != "" {
				parts = append(parts, v)
			}
		}
		line := strings.Join(parts, ", ")
		if line == "" {
			line = derefString(a.FreeText)
		}
		if line == "" {
			line = a.OriginalValue
		}
		if p := byID[a.PersonID]; p != nil {
			p.add("place", "Address", line)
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
	current := s.dialect.BoolTrueExpr("is_current")
	rows, err := tx.QueryContext(ctx, `
 SELECT person_id, 'name' AS kind, 'Name' AS label, COALESCE(formatted, original_value) AS value
 FROM person_names WHERE active_until IS NULL AND superseded_at IS NULL
 UNION ALL SELECT person_id, address_kind, '', normalized_value FROM person_contact_points
 WHERE address_kind IN ('email','phone') AND active_until IS NULL AND superseded_at IS NULL
 UNION ALL SELECT person_id, 'title', 'Title', title FROM employments WHERE title IS NOT NULL AND `+current+`
 UNION ALL SELECT person_id, 'title', 'Role', role FROM employments WHERE role IS NOT NULL AND `+current+`
 UNION ALL SELECT person_id, 'place', 'Work location', location FROM employments WHERE location IS NOT NULL AND `+current+`
 UNION ALL SELECT v.person_id, CASE WHEN d.universal_id=? THEN 'place'
 WHEN d.universal_id IN (?,?) THEN 'note' ELSE 'attribute' END, d.label, v.value_text
 FROM person_attribute_values v JOIN attribute_definitions d ON d.id=v.definition_id
 WHERE v.active_until IS NULL AND v.superseded_at IS NULL AND v.value_text IS NOT NULL
 AND d.object_type='person' AND `+s.dialect.BoolTrueExpr("d.is_active")+`
 AND d.universal_id<>? AND (d.universal_id IN (?,?) OR
 (`+s.dialect.BoolTrueExpr("d.is_searchable")+` AND NOT (`+s.dialect.BoolTrueExpr("d.is_sensitive")+`)))
 ORDER BY 1,2,3,4`, AttributeUniversalIDLocation, AttributeUniversalIDNotes, AttributeUniversalIDHowWeMet,
		AttributeUniversalIDBirthplace, AttributeUniversalIDNotes, AttributeUniversalIDHowWeMet)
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
