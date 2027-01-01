package store

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

type PersonDuplicateScanResult struct {
	PeopleChecked     int `json:"people_checked"`
	CandidatesAdded   int `json:"candidates_added"`
	CandidatesRemoved int `json:"candidates_removed"`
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
	countHolders := reviews == nil
	for _, c := range reviews {
		d.side(c.LeftKind, c.LeftID)
		d.side(c.RightKind, c.RightID)
		countHolders = countHolders || c.NormalizedValue != nil && (c.Basis == IdentityMatchEmail || c.Basis == IdentityMatchPhone)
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
	if !countHolders && len(d.people) == 0 {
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
		key := duplicateKey{IdentityMatchBasis(kind), value}
		if d.holders[key] == nil {
			d.holders[key] = map[int64]bool{}
		}
		d.holders[key][owner] = true
		if p := d.people[owner]; p != nil {
			p.Detail = cmp.Or(p.Detail, value)
		}
	}
	var kind ContactAddressKind
	var value string
	err = duplicateRows(ctx, tx, `SELECT person_id,address_kind,normalized_value FROM person_contact_points
 WHERE address_kind IN ('email','phone') AND service_id IS NULL AND active_until IS NULL AND superseded_at IS NULL ORDER BY id`, nil, func() {
		if countHolders || d.people[id] != nil {
			add(id, kind, value)
		}
	}, &id, &kind, &value)
	if err != nil {
		return d, err
	}
	var members []int64
	for m, owner := range d.members {
		if countHolders || d.people[owner] != nil {
			members = append(members, m)
		}
	}
	err = s.eachMemberContact(ctx, tx, members, func(m int64, p personCreateContactPoint) { add(d.members[m], p.kind, p.normalized) })
	return d, err
}

func (d duplicateIndex) matches() map[duplicatePair]duplicateKey {
	pairs := map[duplicatePair]duplicateKey{}
	names := map[string][]int64{}
	for id, p := range d.people {
		words, _ := duplicateName(p.Name)
		if len(words) >= 2 {
			key := words[0] + " " + words[len(words)-1]
			names[key] = append(names[key], id)
		}
	}
	blocks := map[string][]int64{}
	for key, ids := range names {
		if len(ids) > personMatchBlockingMaxParticipantsPerEmail {
			continue
		}
		first, last, _ := strings.Cut(key, " ")
		parts := []string{first}
		if utf8.RuneCountInString(first) >= 4 {
			parts = append(parts, directoryDeleteKeys(first)...)
		}
		for _, part := range parts {
			k := part + " " + last
			for _, a := range ids {
				for _, b := range blocks[k] {
					if duplicateNameReason(d.people[a].Name, d.people[b].Name) != "" {
						pairs[duplicatePair{min(a, b), max(a, b)}] = duplicateKey{basis: IdentityMatchDisplayName}
					}
				}
				blocks[k] = append(blocks[k], a)
			}
		}
	}
	for key, owners := range d.holders {
		if len(owners) > personMatchBlockingMaxParticipantsPerEmail {
			continue
		}
		for a := range owners {
			for b := range owners {
				pair := duplicatePair{a, b}
				old := pairs[pair]
				better := old.basis == "" || old.basis == IdentityMatchDisplayName || key.basis < old.basis
				if a < b && (better || key.basis == old.basis && key.value < old.value) {
					pairs[pair] = key
				}
			}
		}
	}
	return pairs
}

const openDuplicate = `source='system' AND state='candidate' AND decided_at IS NULL AND decided_by IS NULL
 AND left_kind='person' AND right_kind='person' AND basis IN ('email','phone','display_name')`

func (s *Store) ScanPersonDuplicatesContext(ctx context.Context) (PersonDuplicateScanResult, error) {
	var result PersonDuplicateScanResult
	var index duplicateIndex
	blocked := map[duplicatePair]bool{}
	type existing struct {
		pair duplicatePair
		key  duplicateKey
	}
	open := map[int64]existing{}
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		var err error
		index, err = s.duplicateIndex(ctx, tx, nil)
		if err != nil {
			return err
		}
		var id, a, b int64
		var key duplicateKey
		var owned bool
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
		return duplicateRows(ctx, tx, `SELECT id,left_kind,COALESCE(`+endpoint("left")+`,0),right_kind,COALESCE(`+endpoint("right")+`,0),basis,COALESCE(normalized_value,''),`+openDuplicate+`
 FROM identity_match_candidates c UNION ALL SELECT 0,'person',source_person_id,'person',new_person_id,'','',FALSE FROM person_splits`, nil, func() {
			x, y := resolve(left, a), resolve(right, b)
			pair := duplicatePair{min(x, y), max(x, y)}
			if owned {
				open[id] = existing{pair, key}
			} else {
				blocked[pair] = true
			}
		}, &id, &left, &a, &right, &b, &key.basis, &key.value, &owned)
	})
	if err != nil {
		return result, err
	}
	result.PeopleChecked = len(index.people)
	pairs := index.matches()
	for p := range blocked {
		delete(pairs, p)
	}
	var remove []int64
	for id, row := range open {
		if pairs[row.pair] == row.key {
			delete(pairs, row.pair)
		} else {
			remove = append(remove, id)
		}
	}
	add := slices.Collect(maps.Keys(pairs))
	for len(remove) > 0 || len(add) > 0 {
		err = s.withTxContext(ctx, func(tx *loggedTx) error {
			if err := s.lockIdentityMutationTxContext(ctx, tx); err != nil {
				return err
			}
			if len(remove) > 0 {
				batch := remove[:min(100, len(remove))]
				remove = remove[len(batch):]
				where, args, err := s.meetingIDsMembership("id", batch)
				if err != nil {
					return err
				}
				r, err := tx.ExecContext(ctx, "DELETE FROM identity_match_candidates WHERE "+openDuplicate+" AND "+where, args...)
				if err != nil {
					return err
				}
				n, err := r.RowsAffected()
				result.CandidatesRemoved += int(n)
				return err
			}
			batch := add[:min(100, len(add))]
			add = add[len(batch):]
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
