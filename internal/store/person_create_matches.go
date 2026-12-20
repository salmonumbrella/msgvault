package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type PersonIfExists string

const (
	PersonIfExistsError  PersonIfExists = "error"
	PersonIfExistsReturn PersonIfExists = "return"
)

type PersonEnsureStatus string

const (
	PersonEnsureCreated         PersonEnsureStatus = "created"
	PersonEnsureMatchedExisting PersonEnsureStatus = "matched_existing"
)

const (
	PersonCreateCodeAmbiguous          = "person_ambiguous"
	PersonCreateCodeMatchesParticipant = "person_matches_participant"
)

type PersonMatchBasis struct {
	Kind          ContactAddressKind `json:"kind"`
	Value         string             `json:"value"`
	Matched       string             `json:"matched" enum:"contact_point,participant,identifier,observation"`
	PersonID      *int64             `json:"person_id" nullable:"true" required:"false"`
	ParticipantID *int64             `json:"participant_id" nullable:"true" required:"false"`
}

type PersonUnappliedContact struct {
	Kind  ContactAddressKind `json:"kind"`
	Value string             `json:"value"`
	Type  string             `json:"type,omitzero"`
}

type PersonEnsureInfo struct {
	Status            PersonEnsureStatus       `json:"status" enum:"created,matched_existing"`
	MatchBasis        []PersonMatchBasis       `json:"match_basis"`
	UnappliedContacts []PersonUnappliedContact `json:"unapplied_contacts"`
}

type PersonCreateCandidate struct {
	PersonID      *int64 `json:"person_id" nullable:"true" required:"false"`
	ParticipantID *int64 `json:"participant_id" nullable:"true" required:"false"`
	Name          string `json:"name"`
}

type PersonAmbiguousError struct {
	Candidates []PersonCreateCandidate `json:"candidates"`
	MatchBasis []PersonMatchBasis      `json:"match_basis"`
}

func (e *PersonAmbiguousError) Error() string {
	return "contacts match multiple people or participant clusters"
}

// PersonCreateNext is promotion guidance for an unbound identity cluster.
// It is local to creation; the candidates list is a separate capability.
type PersonCreateNext struct {
	CLI []string            `json:"cli"`
	MCP PersonCreateMCPNext `json:"mcp"`
}

type PersonCreateMCPNext struct {
	Tool      string           `json:"tool"`
	Arguments map[string]int64 `json:"arguments"`
}

type PersonMatchesParticipantError struct {
	ParticipantID int64              `json:"participant_id"`
	MatchBasis    []PersonMatchBasis `json:"match_basis"`
	Next          *PersonCreateNext  `json:"next"`
}

func (e *PersonMatchesParticipantError) Error() string {
	return fmt.Sprintf("contacts match participant %d; use msgvault person promote %d", e.ParticipantID, e.ParticipantID)
}

// Refusal looks up one value. Return mode and meeting prep can look up
// a set, retaining the value that supplied each piece of evidence.
func personCreateCuratedMatch(condition string) string {
	return `c.address_kind = ? AND c.normalized_value ` + condition + `
		AND c.active_until IS NULL AND c.superseded_at IS NULL`
}

func personCreateObservedMatches(kind ContactAddressKind, condition string) string {
	primary := "LOWER(email_address)"
	if kind == ContactAddressPhone {
		primary = "phone_number"
	}
	return `SELECT id AS participant_id, 'participant' AS matched, ` + primary + ` AS value FROM participants WHERE ` + primary + " " + condition + `
		UNION
		SELECT participant_id, 'identifier', LOWER(identifier_value) FROM participant_identifiers WHERE LOWER(identifier_value) ` + condition + `
		UNION
		SELECT o.participant_id, 'observation', o.normalized_value FROM participant_contact_observations o
		WHERE o.address_kind = ? AND o.normalized_value ` + condition + `
		  AND o.active_until IS NULL AND o.superseded_at IS NULL`
}

type personCreateMatches struct {
	basis                []PersonMatchBasis
	people, participants map[int64]bool
}

func newPersonCreateMatches() *personCreateMatches {
	return &personCreateMatches{basis: []PersonMatchBasis{}, people: map[int64]bool{}, participants: map[int64]bool{}}
}

func (s *Store) collectPersonContactMatchesTx(
	ctx context.Context, tx *loggedTx, points []personCreateContactPoint, formatted serviceFormattedContactOwners,
) (*personCreateMatches, error) {
	matches := newPersonCreateMatches()
	_, _, err := matchContactPointsTx(ctx, tx, points, formatted, nil, func(personCreateContactPoint) *personCreateMatches { return matches })
	return matches, err
}

// matchContactPointsTx resolves each point independently before accumulating
// evidence into one profile (creation) or separate profiles (invitations).
func matchContactPointsTx(
	ctx context.Context, tx *loggedTx, points []personCreateContactPoint, formatted serviceFormattedContactOwners,
	extra map[int64]struct{}, target func(personCreateContactPoint) *personCreateMatches,
) (map[int64]int64, map[int64][]int64, error) {
	values := map[ContactAddressKind][]string{}
	for _, point := range points {
		values[point.kind] = append(values[point.kind], point.normalized)
	}
	byKey := map[string][]PersonMatchBasis{}
	ids := map[int64]struct{}{}
	maps.Copy(ids, extra)
	for kind, requested := range values {
		for batch := range slices.Chunk(requested, 500) {
			if err := loadContactBasisTx(ctx, tx, kind, batch, byKey); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, point := range points {
		key := serviceFormattedContactKey(point.kind, point.normalized)
		found := byKey[key]

		// Values a service stored in its own form, such as Telegram phones
		// kept as typed or Matrix emails kept with their case, are matched the
		// same way refusal mode matches them.
		for _, owner := range formatted.persons[key] {
			found = append(found, PersonMatchBasis{
				Kind: point.kind, Value: point.normalized, Matched: "contact_point", PersonID: new(owner.id),
			})
		}
		for _, owner := range formatted.participants[key] {
			found = append(found, PersonMatchBasis{
				Kind: point.kind, Value: point.normalized, Matched: "observation", ParticipantID: new(owner.id),
			})
		}
		byKey[key] = found
		for _, match := range found {
			if match.ParticipantID != nil {
				ids[*match.ParticipantID] = struct{}{}
			}
		}
	}
	clusters, bound, err := contactClustersTx(ctx, tx, ids)
	if err != nil {
		return nil, nil, err
	}
	for _, point := range points {
		matches := target(point)
		found := byKey[serviceFormattedContactKey(point.kind, point.normalized)]
		curated := slices.ContainsFunc(found, func(m PersonMatchBasis) bool { return m.PersonID != nil })
		for _, match := range found {
			if match.PersonID != nil {
				matches.basis = append(matches.basis, match)
				matches.people[*match.PersonID] = true
				continue
			}
			root := clusters[*match.ParticipantID]
			if len(bound[root]) == 0 {
				// Curated ownership suppresses only redundant unbound evidence
				// on this contact. Bound people and other contacts still count.
				if !curated {
					matches.basis = append(matches.basis, match)
					matches.participants[root] = true
				}
			} else {
				for _, id := range bound[root] {
					evidence := match
					evidence.PersonID = new(id)
					matches.basis = append(matches.basis, evidence)
					matches.people[id] = true
				}
			}
		}
	}
	return clusters, bound, nil
}

func loadContactBasisTx(ctx context.Context, tx *loggedTx, kind ContactAddressKind, requested []string, byKey map[string][]PersonMatchBasis) error {
	const condition = "IN (SELECT value FROM requested)"
	query := `WITH requested(value) AS (VALUES %s)
			SELECT c.person_id, 0, 'contact_point', c.normalized_value FROM person_contact_points c WHERE ` + personCreateCuratedMatch(condition) + `
			UNION
			SELECT 0, participant_id, matched, value FROM (` + personCreateObservedMatches(kind, condition) + `) observed
			ORDER BY 1, 2, 3`
	binds := make([]string, len(requested))
	args := make([]any, 0, len(requested)+2)
	for i, value := range requested {
		binds[i] = "(CAST(? AS TEXT))"
		args = append(args, value)
	}
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(query, strings.Join(binds, ",")), append(args, kind, kind)...)
	if err != nil {
		return fmt.Errorf("collect person contact matches: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var personID, participantID int64
		match := PersonMatchBasis{Kind: kind}
		if err := rows.Scan(&personID, &participantID, &match.Matched, &match.Value); err != nil {
			return err
		}
		if personID > 0 {
			match.PersonID = new(personID)
		}
		if participantID > 0 {
			match.ParticipantID = new(participantID)
		}
		key := serviceFormattedContactKey(kind, match.Value)
		byKey[key] = append(byKey[key], match)
	}
	return rows.Err()
}

func contactClustersTx(ctx context.Context, tx *loggedTx, ids map[int64]struct{}) (map[int64]int64, map[int64][]int64, error) {
	if len(ids) == 0 {
		return nil, nil, nil
	}
	var edges []linkEdge
	err := queryInChunksContext(ctx, tx, slices.Collect(maps.Keys(ids)), nil, componentEdgesSQL, func(rows *loggedRows) error {
		var e linkEdge
		if err := rows.Scan(&e.a, &e.b); err != nil {
			return err
		}
		edges = append(edges, e)
		ids[e.a], ids[e.b] = struct{}{}, struct{}{}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	clusters := clustersFromEdges(edges)
	for id := range ids {
		if clusters[id] == 0 {
			clusters[id] = id
		}
	}
	bound := map[int64][]int64{}
	err = queryInChunksContext(ctx, tx, slices.Collect(maps.Keys(ids)), nil,
		`SELECT participant_id, person_id FROM person_participants WHERE participant_id IN (%s)`, func(rows *loggedRows) error {
			var id, person int64
			if err := rows.Scan(&id, &person); err != nil {
				return err
			}
			root := clusters[id]
			bound[root] = append(bound[root], person)
			return nil
		})
	if err != nil {
		return nil, nil, err
	}
	for root, people := range bound {
		slices.Sort(people)
		bound[root] = slices.Compact(people)
	}
	return clusters, bound, nil
}

func (s *Store) resolvePersonCreateMatchesTx(ctx context.Context, tx *loggedTx, points []personCreateContactPoint, matches *personCreateMatches) (*Person, error) {
	people := slices.Sorted(maps.Keys(matches.people))
	participants := slices.Sorted(maps.Keys(matches.participants))
	if len(people) == 1 && len(participants) == 0 {
		person, err := s.getPersonTx(ctx, tx, people[0])
		if err != nil {
			return nil, err
		}
		info := &PersonEnsureInfo{Status: PersonEnsureMatchedExisting, MatchBasis: matches.basis, UnappliedContacts: []PersonUnappliedContact{}}
		for _, point := range points {
			matched := false
			for _, match := range matches.basis {
				if match.Kind == point.kind && match.Value == point.normalized {
					matched = true
					break
				}
			}
			if !matched {
				info.UnappliedContacts = append(info.UnappliedContacts, PersonUnappliedContact{Kind: point.kind, Value: point.value, Type: point.typeToken})
			}
		}
		person.Ensure = info
		return person, nil
	}
	if len(people) == 0 && len(participants) == 1 {
		id := participants[0]
		return nil, &PersonMatchesParticipantError{ParticipantID: id, MatchBasis: matches.basis, Next: &PersonCreateNext{CLI: []string{"msgvault", string(AttributeObjectPerson), "promote", strconv.FormatInt(id, 10), "--json"}, MCP: PersonCreateMCPNext{Tool: "promote_person", Arguments: map[string]int64{"participant_id": id}}}}
	}
	candidates := []PersonCreateCandidate{}
	const personTable = "persons"
	for _, group := range []struct {
		ids   []int64
		table string
	}{{people, personTable}, {participants, "participants"}} {
		for _, id := range group.ids {
			candidate := PersonCreateCandidate{}
			if group.table == personTable {
				candidate.PersonID = new(id)
			} else {
				candidate.ParticipantID = new(id)
			}
			if err := tx.QueryRowContext(ctx, `SELECT COALESCE(display_name, '') FROM `+group.table+` WHERE id = ?`, id).Scan(&candidate.Name); err != nil {
				return nil, fmt.Errorf("load creation match name: %w", err)
			}
			candidates = append(candidates, candidate)
		}
	}
	return nil, &PersonAmbiguousError{Candidates: candidates, MatchBasis: matches.basis}
}
