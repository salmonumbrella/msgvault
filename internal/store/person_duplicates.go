package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
)

type PersonDuplicateScanResult struct {
	PeopleChecked   int `json:"people_checked"`
	CandidatesAdded int `json:"candidates_added"`
}

type duplicatePair struct{ a, b int64 }
type duplicateKey struct {
	basis IdentityMatchBasis
	value string
}
type duplicateFacts struct {
	PersonDuplicateSide

	employer, place string
}
type duplicateIndex struct {
	people  map[int64]*duplicateFacts
	senders map[int64]*duplicateFacts
	members map[int64]int64
	holders map[duplicateKey]map[int64]bool
}

func duplicateRows(ctx context.Context, tx *loggedTx, query string, args []any, visit func(), dest ...any) error {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		visit()
	}
	return rows.Err()
}

// Reserve the page's endpoints before filling them in bulk.
func (d duplicateIndex) side(kind IdentityMatchEndpointKind, id int64) *duplicateFacts {
	sides := d.people
	if kind == IdentityMatchParticipant {
		if owner := d.members[id]; owner != 0 {
			id = owner
		} else {
			sides = d.senders
		}
	} else if kind != IdentityMatchPerson {
		return &duplicateFacts{}
	}
	if sides[id] == nil {
		sides[id] = &duplicateFacts{}
	}
	return sides[id]
}

func (s *Store) duplicateIndex(ctx context.Context, tx *loggedTx, reviews []IdentityMatchCandidate) (duplicateIndex, error) {
	d := duplicateIndex{map[int64]*duplicateFacts{}, map[int64]*duplicateFacts{}, map[int64]int64{}, map[duplicateKey]map[int64]bool{}}
	var id, member int64
	edges, err := s.loadLinkEdgesTxContext(ctx, tx)
	if err != nil {
		return d, err
	}
	adj := buildAdjacency(edges)
	if err := duplicateRows(ctx, tx, "SELECT participant_id,person_id FROM person_participants", nil, func() {
		if d.members[member] == 0 {
			for m := range componentOfAdj(member, adj) {
				d.members[m] = id
			}
		}
	}, &member, &id); err != nil {
		return d, err
	}
	var name, employer, place string

	for _, c := range reviews {
		d.side(c.LeftKind, c.LeftID)
		d.side(c.RightKind, c.RightID)
		if c.NormalizedValue != nil && (c.Basis == IdentityMatchEmail || c.Basis == IdentityMatchPhone) {
			d.holders[duplicateKey{c.Basis, *c.NormalizedValue}] = map[int64]bool{}
		}
	}
	if len(d.senders) > 0 {
		filter, args, err := s.meetingIDsMembership("p.id", slices.Collect(maps.Keys(d.senders)))
		if err != nil {
			return d, err
		}
		query := `SELECT p.id,p.display_name FROM participants p WHERE ` + filter + ` AND p.display_name IS NOT NULL AND ` + FullParticipantNameWhere("p.id", "p.display_name")
		if err := duplicateRows(ctx, tx, query, args, func() { d.senders[id].Name = name }, &id, &name); err != nil {
			return d, err
		}
	}
	if reviews != nil && len(d.holders) == 0 && len(d.people) == 0 {
		return d, nil
	}
	var args []any
	query := "SELECT id, COALESCE(display_name,''), '', '' FROM persons"
	if len(d.people) > 0 {
		filter, ids, err := s.meetingIDsMembership("p.id", slices.Collect(maps.Keys(d.people)))
		if err != nil {
			return d, err
		}
		args = append([]any{AttributeUniversalIDLocation}, ids...)
		query = `SELECT p.id,COALESCE(p.display_name,''),COALESCE(o.name,''),COALESCE((
 SELECT v.value_text FROM person_attribute_values v JOIN attribute_definitions a ON a.id=v.definition_id
 WHERE v.person_id=p.id AND a.universal_id=? AND v.active_until IS NULL AND v.superseded_at IS NULL ORDER BY v.id LIMIT 1),'')
 FROM persons p LEFT JOIN employments e ON e.person_id=p.id AND e.is_primary AND e.is_current
 LEFT JOIN organizations o ON o.id=e.organization_id WHERE ` + filter
	}
	if reviews == nil || len(d.people) > 0 {
		if err := duplicateRows(ctx, tx, query, args, func() {
			d.people[id] = &duplicateFacts{PersonDuplicateSide{Name: name}, employer, place}
		}, &id, &name, &employer, &place); err != nil {
			return d, err
		}
	}
	add := func(owner int64, kind ContactAddressKind, value string) {
		if p := d.people[owner]; p != nil {
			p.Detail = cmp.Or(p.Detail, value)
		}
		key := duplicateKey{IdentityMatchBasis(kind), value}
		if d.holders[key] == nil {
			if reviews != nil {
				return
			}
			d.holders[key] = map[int64]bool{}
		}
		d.holders[key][owner] = true
	}
	var kind ContactAddressKind
	var value string
	var where string
	args = nil
	if reviews != nil {
		where, args, err = s.reviewContacts(d, slices.Collect(maps.Keys(d.people)), false)
		if err != nil {
			return d, err
		}
	}
	err = duplicateRows(ctx, tx, `SELECT person_id,address_kind,normalized_value FROM person_contact_points
 WHERE address_kind IN ('email','phone') AND service_id IS NULL AND active_until IS NULL AND superseded_at IS NULL`+where+` ORDER BY id`, args, func() { add(id, kind, value) }, &id, &kind, &value)
	if err != nil || len(d.members) == 0 {
		return d, err
	}
	members := slices.Collect(maps.Keys(d.members))
	if reviews != nil {
		page := slices.DeleteFunc(slices.Clone(members), func(m int64) bool { return d.people[d.members[m]] == nil })
		if len(d.holders) == 0 {
			members, where, args = page, "", nil
		} else {
			where, args, err = s.reviewContacts(d, page, true)
			if err != nil {
				return d, err
			}
		}
	}
	err = s.eachMemberContact(ctx, tx, members, where, args, func(m int64, p personCreateContactPoint) { add(d.members[m], p.kind, p.normalized) })
	return d, err
}

// A review needs each side's detail and other holders of just the page's values.
// Linked values are normalized again in Go before counting a person.
func (s *Store) reviewContacts(d duplicateIndex, ids []int64, linked bool) (string, []any, error) {
	owner, kind, value := "person_id", "address_kind", "normalized_value"
	if linked {
		owner, kind, value = "participant_id", "kind", "value"
	}
	var terms []string
	var args []any
	if len(ids) > 0 {
		filter, params, err := s.meetingIDsMembership(owner, ids)
		if err != nil {
			return "", nil, err
		}
		terms = append(terms, filter)
		args = params
	}
	for _, basis := range []IdentityMatchBasis{IdentityMatchEmail, IdentityMatchPhone} {
		var values []any
		for k := range d.holders {
			if k.basis != basis {
				continue
			}
			v := k.value
			if linked && basis == IdentityMatchPhone {
				// Separators, trunk prefixes and the iMessage wrapper can surround
				// the digits. A US local number can omit the country code.
				digits := strings.TrimPrefix(v, "+")
				if len(digits) == 11 {
					digits = strings.TrimPrefix(digits, "1")
				}
				v = "%" + strings.Join(strings.Split(digits, ""), "%") + "%"
			}
			values = append(values, v)
		}
		if len(values) == 0 {
			continue
		}
		column := value
		if linked && basis == IdentityMatchEmail {
			column = s.dialect.UnicodeLowerExpression("TRIM(value)")
		}
		match := column + " IN (" + sqlPlaceholders(len(values)) + ")"
		if linked && basis == IdentityMatchPhone {
			match = strings.TrimSuffix(strings.Repeat("COALESCE(bridge,value) LIKE ? OR ", len(values)), " OR ")
		}
		terms = append(terms, "("+kind+"=? AND ("+match+"))")
		args = append(append(args, basis), values...)
	}
	return " AND (" + strings.Join(terms, " OR ") + ")", args, nil
}

func (d duplicateIndex) matches(scope map[int64]bool) map[duplicatePair]duplicateKey {
	pairs := map[duplicatePair]duplicateKey{}
	blocks := map[string][]int64{}
	for id, p := range d.people {
		words, _ := duplicateName(p.Name)
		if len(words) < 2 {
			continue
		}
		first, last := words[0], words[len(words)-1]
		parts := []string{first}
		if fourLetters(first) {
			parts = append(parts, directoryDeleteKeys(first)...)
		}
		for _, part := range parts {
			key := part + " " + last
			blocks[key] = append(blocks[key], id)
		}
	}
	eachPair := func(ids []int64, visit func(duplicatePair)) {
		for _, a := range ids {
			if scope != nil && !scope[a] {
				continue
			}
			for _, b := range ids {
				// Visit once, even if both people came from this import.
				if a < b || a > b && scope != nil && !scope[b] {
					visit(duplicatePair{min(a, b), max(a, b)})
				}
			}
		}
	}
	for _, ids := range blocks {
		eachPair(ids, func(pair duplicatePair) {
			if _, found := pairs[pair]; !found && duplicateNameReason(d.people[pair.a].Name, d.people[pair.b].Name) != "" {
				pairs[pair] = duplicateKey{basis: IdentityMatchDisplayName}
			}
		})
	}
	for key, owners := range d.holders {
		if len(owners) < 2 || len(owners) > personMatchBlockingMaxParticipantsPerEmail {
			continue
		}
		eachPair(slices.Collect(maps.Keys(owners)), func(pair duplicatePair) {
			old := pairs[pair]
			better := old.basis == "" || old.basis == IdentityMatchDisplayName || key.basis < old.basis
			if better || key.basis == old.basis && key.value < old.value {
				pairs[pair] = key
			}
		})
	}
	return pairs
}

func (s *Store) ScanPersonDuplicatesContext(ctx context.Context) (PersonDuplicateScanResult, error) {
	return s.scanPersonDuplicates(ctx, 0)
}

func (s *Store) scanPersonDuplicates(ctx context.Context, importID int64) (PersonDuplicateScanResult, error) {
	var result PersonDuplicateScanResult
	var index duplicateIndex
	var scope map[int64]bool
	blocked := map[duplicatePair]bool{}
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		if importID != 0 {
			scope = map[int64]bool{}
			var id int64
			err := duplicateRows(ctx, tx, `SELECT p.id FROM person_import_entries e
 LEFT JOIN person_uid_aliases a ON a.retired_uid=e.person_uid
 JOIN persons p ON p.vcard_uid=e.person_uid OR p.id=a.surviving_person_id
 WHERE e.import_id=?`, []any{importID}, func() { scope[id] = true }, &id)
			if err != nil || len(scope) == 0 {
				return err
			}
		}
		var err error
		index, err = s.duplicateIndex(ctx, tx, nil)
		if err != nil {
			return err
		}
		var a, b int64
		var left, right IdentityMatchEndpointKind
		resolve := func(kind IdentityMatchEndpointKind, id int64) int64 {
			if kind == IdentityMatchParticipant || kind == IdentityMatchObservation {
				return index.members[id]
			}
			return id
		}
		endpoint := func(side string) string {
			return strings.ReplaceAll(`CASE SIDE_kind WHEN 'observation' THEN (SELECT participant_id FROM participant_contact_observations WHERE id=c.SIDE_id)
 WHEN 'contact_point' THEN (SELECT person_id FROM person_contact_points WHERE id=c.SIDE_id)
 WHEN 'carddav_resource' THEN (SELECT person_id FROM carddav_resources WHERE id=c.SIDE_id) ELSE SIDE_id END`, "SIDE", side)
		}
		return duplicateRows(ctx, tx, `SELECT left_kind,COALESCE(`+endpoint("left")+`,0),right_kind,COALESCE(`+endpoint("right")+`,0)
 FROM identity_match_candidates c UNION ALL SELECT 'person',source_person_id,'person',new_person_id FROM person_splits`, nil, func() {
			x, y := resolve(left, a), resolve(right, b)
			if scope == nil || scope[x] || scope[y] {
				blocked[duplicatePair{min(x, y), max(x, y)}] = true
			}
		}, &left, &a, &right, &b)
	})
	if err != nil || index.people == nil {
		return result, err
	}
	result.PeopleChecked = len(index.people)
	pairs := index.matches(scope)
	for p := range blocked {
		delete(pairs, p)
	}
	for batch := range slices.Chunk(slices.Collect(maps.Keys(pairs)), 100) {
		err = s.withTxContext(ctx, func(tx *loggedTx) error {
			if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
				return err
			}
			for _, p := range batch {
				k := pairs[p]
				in := IdentityMatchCandidateInput{Basis: k.basis, NormalizedValue: stringPtrOrNil(k.value), Source: ProvenanceSystem, State: IdentityMatchStateCandidate}
				_, added, err := s.upsertIdentityMatchCandidateTx(ctx, tx, in, IdentityMatchPerson, p.a, IdentityMatchPerson, p.b, nil, false)
				if err != nil {
					return err
				}
				if added {
					result.CandidatesAdded++
				}
			}
			return nil
		})
		if err != nil {
			return result, err
		}
	}
	return result, nil
}
