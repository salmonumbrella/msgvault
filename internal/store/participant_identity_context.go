package store

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"strings"

	"go.kenn.io/msgvault/internal/beeperidentity"
	"go.kenn.io/msgvault/internal/sourcescope"
)

// ParticipantIdentityContext is the live-store detail omitted from the
// analytical person cache. It is read only and scoped to the requested members.
type ParticipantIdentityContext struct {
	Members     []ParticipantIdentityMember
	Identifiers []ParticipantIdentifierContext
	Links       []ParticipantLinkContext
}

// ParticipantIdentityMember describes a participant in the requested cluster.
type ParticipantIdentityMember struct {
	ParticipantID int64
	DisplayName   string
	Email         string
	Phone         string
}

// ParticipantIdentifierContext gives an identifier its stored service and scope.
type ParticipantIdentifierContext struct {
	ParticipantID   int64  `json:"participant_id"`
	Type            string `json:"type"`
	Value           string `json:"value"`
	DisplayValue    string `json:"display_value"`
	NormalizedValue string `json:"-"`
	ServiceSlug     string `json:"service_slug"`
	ServiceLabel    string `json:"service_label"`
	ScopeKind       string `json:"scope_kind"`
	ScopeValue      string `json:"scope_value"`
}

// ParticipantLinkContext records the origin of a link between cluster members.
type ParticipantLinkContext struct {
	ParticipantA int64
	ParticipantB int64
	OriginKind   string
	Source       string
	Basis        string
}

// GetParticipantIdentityContext returns raw display and provenance context for
// explicit archive inspection. loggedDB rebinds each query for PostgreSQL.
func (s *Store) GetParticipantIdentityContext(
	ctx context.Context, participantIDs []int64,
) (*ParticipantIdentityContext, error) {
	return s.getParticipantIdentityContext(ctx, ReadDBContext(ctx, s.db.DB), participantIDs, true, false)
}

// GetFullParticipantIdentityContext returns display and provenance context
// filtered so names, contact values, and identifiers backed only by excluded
// conversations are omitted.
func (s *Store) GetFullParticipantIdentityContext(
	ctx context.Context, participantIDs []int64,
) (*ParticipantIdentityContext, error) {
	return s.getParticipantIdentityContext(ctx, ReadDBContext(ctx, s.db.DB), participantIDs, true, true)
}

// presentParticipantIdentifiers hides opaque Beeper display text in a read copy.
// Raw type and value keep the stored identity.
func presentParticipantIdentifiers(identifiers []ParticipantIdentifierContext) {
	for i, identifier := range identifiers {
		if identifier.Type == sourceTypeBeeper && !strings.HasPrefix(identifier.DisplayValue, "+") && (identifier.DisplayValue == identifier.Value ||
			strings.HasPrefix(identifier.Value, beeperidentity.Prefix+":") && strings.HasSuffix(identifier.Value, ":"+beeperidentity.EncodePart(identifier.DisplayValue))) {
			identifiers[i].DisplayValue = ""
		}
	}
}

func (s *Store) getParticipantIdentityContext(ctx context.Context, reader SQLReader, participantIDs []int64, links, policyFilter bool) (*ParticipantIdentityContext, error) {
	result := &ParticipantIdentityContext{}
	if len(participantIDs) == 0 {
		return result, nil
	}
	ids := make([]int64, 0, len(participantIDs))
	wanted := make(map[int64]struct{}, len(participantIDs))
	for _, id := range participantIDs {
		if id <= 0 {
			continue
		}
		if _, exists := wanted[id]; exists {
			continue
		}
		wanted[id] = struct{}{}
		ids = append(ids, id)
	}
	const chunkSize = 300 // below SQLite's older 999-placeholder limit
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		chunk := ids[start:end]
		args := make([]any, len(chunk))
		for i, id := range chunk {
			args[i] = id
		}
		in := placeholders(len(chunk))
		if sourcescope.Restricted(ctx) {
			if err := s.readScopedIdentifiers(ctx, reader, &result.Identifiers, in, args); err != nil {
				return nil, err
			}
			continue
		}
		if err := s.readParticipantIdentityMembers(ctx, reader, &result.Members, in, args, policyFilter); err != nil {
			return nil, err
		}
		if err := s.readParticipantIdentifierContext(ctx, reader, &result.Identifiers, in, args); err != nil {
			return nil, err
		}
		if links {
			if err := s.readParticipantLinkContext(ctx, reader, &result.Links, wanted, in, args); err != nil {
				return nil, err
			}
		}
	}
	return result, nil
}

func (s *Store) readParticipantIdentityMembers(
	ctx context.Context, reader SQLReader, dest *[]ParticipantIdentityMember, in string, args []any, policyFilter bool,
) error {
	query := fmt.Sprintf(`SELECT p.id,
		COALESCE(p.display_name, ''), COALESCE(p.email_address, ''), COALESCE(p.phone_number, '')
		FROM participants p WHERE p.id IN (%s) ORDER BY p.id`, in)
	if policyFilter {
		query = fmt.Sprintf(`SELECT p.id,
			CASE WHEN COALESCE(p.display_name, '') <> '' AND %s THEN p.display_name ELSE '' END,
			CASE WHEN COALESCE(p.email_address, '') <> '' AND %s THEN p.email_address ELSE '' END,
			CASE WHEN COALESCE(p.phone_number, '') <> '' AND %s THEN p.phone_number ELSE '' END
			FROM participants p WHERE p.id IN (%s) ORDER BY p.id`,
			FullParticipantNameWhere("p.id", "p.display_name"),
			FullParticipantValueWhere("p.id", "'email'", "p.email_address"),
			FullParticipantValueWhere("p.id", "'phone'", "p.phone_number"),
			in)
	}
	rows, err := reader.QueryContext(ctx, s.Rebind(query), args...)
	if err != nil {
		return fmt.Errorf("read participant identity members: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var member ParticipantIdentityMember
		if err := rows.Scan(&member.ParticipantID, &member.DisplayName, &member.Email, &member.Phone); err != nil {
			return fmt.Errorf("scan participant identity member: %w", err)
		}
		*dest = append(*dest, member)
	}
	return rows.Err()
}

func (s *Store) readParticipantIdentifierContext(
	ctx context.Context, reader SQLReader, dest *[]ParticipantIdentifierContext, in string, args []any,
) error {
	rows, err := reader.QueryContext(ctx, s.Rebind(fmt.Sprintf(`SELECT pi.participant_id,
		pi.identifier_type, pi.identifier_value, COALESCE(pi.display_value, ''), COALESCE(cs.slug, ''),
		COALESCE(cs.display_label, ''), COALESCE(pi.scope_kind, ''),
		COALESCE(pi.scope_value, ''), COALESCE(cs.normalization, '')
		FROM participant_identifiers pi
		LEFT JOIN communication_services cs ON cs.id = pi.service_id
		WHERE pi.participant_id IN (%s)
		ORDER BY pi.participant_id, pi.id`, in)), args...)
	if err != nil {
		return fmt.Errorf("read participant identifier context: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var identifier ParticipantIdentifierContext
		var strategy string
		if err := rows.Scan(&identifier.ParticipantID, &identifier.Type, &identifier.Value, &identifier.DisplayValue,
			&identifier.ServiceSlug, &identifier.ServiceLabel, &identifier.ScopeKind,
			&identifier.ScopeValue, &strategy); err != nil {
			return fmt.Errorf("scan participant identifier context: %w", err)
		}
		var service *CommunicationService
		if strategy != "" {
			service = &CommunicationService{Normalization: strategy}
		}
		identifier.NormalizedValue, _ = NormalizeServiceValue(service, ContactAddressKind(identifier.Type), identifier.Value)
		if identifier.Type == sourceTypeBeeper && !isExactMailbox(identifier.Value) && !strings.HasPrefix(identifier.Value, "+") {
			identifier.NormalizedValue = identifier.Type + ":" + identifier.Value
		}
		*dest = append(*dest, identifier)
	}
	return rows.Err()
}

func (s *Store) readParticipantLinkContext(
	ctx context.Context, reader SQLReader, dest *[]ParticipantLinkContext, wanted map[int64]struct{}, in string, args []any,
) error {
	rows, err := reader.QueryContext(ctx, s.Rebind(fmt.Sprintf(`SELECT pl.participant_a,
		pl.participant_b, pl.identity_match_candidate_id,
		COALESCE(imc.source, ''), COALESCE(imc.basis, '')
		FROM participant_links pl
		LEFT JOIN identity_match_candidates imc ON imc.id = pl.identity_match_candidate_id
		WHERE pl.participant_a IN (%s)
		ORDER BY pl.participant_a, pl.participant_b`, in)), args...)
	if err != nil {
		return fmt.Errorf("read participant link context: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var link ParticipantLinkContext
		var candidateID sql.NullInt64
		if err := rows.Scan(&link.ParticipantA, &link.ParticipantB, &candidateID,
			&link.Source, &link.Basis); err != nil {
			return fmt.Errorf("scan participant link context: %w", err)
		}
		if _, ok := wanted[link.ParticipantB]; !ok {
			continue
		}
		if candidateID.Valid {
			link.OriginKind = "candidate"
		} else {
			link.OriginKind = "manual"
		}
		*dest = append(*dest, link)
	}
	return rows.Err()
}

// ParticipantAddress reconciles a member's email and phone with its identifiers.
// IdentityKey compares addresses across participants and saved contact points.
type ParticipantAddress struct {
	ParticipantIdentifierContext

	IdentityKey            string `json:"identity_key"`
	ParticipantDisplayName string `json:"participant_display_name"`
}

func addressIdentityKey(service, scopeKind, scopeValue, normalized string) string {
	key, _ := json.Marshal([4]string{service, scopeKind, scopeValue, normalized})
	return string(key)
}

func participantAddresses(identities *ParticipantIdentityContext, observations []ParticipantContactObservation) ([]ParticipantAddress, []int64) {
	addresses, ids := []ParticipantAddress{}, []int64{}
	for i, identifier := range identities.Identifiers {
		if identifier.ServiceSlug == "" && identifier.ScopeKind == "" && identifier.ScopeValue == "" {
			identifier = ordinaryAddress(identifier)
		}
		if text := cmp.Or(identifier.DisplayValue, identifier.Value); identifier.Type == sourceTypeBeeper && strings.HasPrefix(text, "+") {
			identifier.DisplayValue = text
		}
		identities.Identifiers[i] = identifier
	}
	presentParticipantIdentifiers(identities.Identifiers)
	byParticipant := make(map[int64][]ParticipantIdentifierContext)
	for _, identifier := range identities.Identifiers {
		byParticipant[identifier.ParticipantID] = append(byParticipant[identifier.ParticipantID], identifier)
	}
	for _, member := range identities.Members {
		ids = append(ids, member.ParticipantID)
		seen := map[string]bool{}
		appendAddress := func(identifier ParticipantIdentifierContext) {
			key := addressIdentityKey(identifier.ServiceSlug, identifier.ScopeKind, identifier.ScopeValue, identifier.NormalizedValue)
			if !seen[key] {
				addresses = append(addresses, ParticipantAddress{ParticipantIdentifierContext: identifier, IdentityKey: key, ParticipantDisplayName: member.DisplayName})
				seen[key] = true
			}
		}
		for _, identifier := range byParticipant[member.ParticipantID] {
			if identifier.Type == sourceTypeBeeper && identifier.ServiceSlug != "" {
				replaced := false
				for _, observation := range observations {
					if observation.ParticipantID != member.ParticipantID || observation.ServiceSlug == nil || *observation.ServiceSlug != identifier.ServiceSlug ||
						derefString(observation.ScopeKind) != identifier.ScopeKind || derefString(observation.ScopeValue) != identifier.ScopeValue ||
						(observation.AddressKind != ContactAddressEmail && observation.AddressKind != ContactAddressPhone && observation.AddressKind != ContactAddressUsername) {
						continue
					}
					address := identifier
					address.Type, address.Value, address.DisplayValue = string(observation.AddressKind), observation.OriginalValue, ""
					address.NormalizedValue = observation.NormalizedValue
					appendAddress(address)
					replaced = true
				}
				if replaced {
					continue
				}
			}
			if identifier.Type == sourceTypeBeeper && strings.HasPrefix(identifier.Value, beeperidentity.Prefix+":") &&
				identifier.ServiceSlug == "" && identifier.ScopeKind == "" && identifier.ScopeValue == "" && (member.Email != "" || member.Phone != "") {
				continue
			}
			if identifier.NormalizedValue == "" || identifier.ServiceSlug == "" {
				identifier.NormalizedValue = identifier.Type + ":" + identifier.Value
			}
			if identifier.Type != sourceTypeBeeper && identifier.DisplayValue == identifier.Value {
				identifier.DisplayValue = ""
			}
			appendAddress(identifier)
		}
		for _, address := range memberContactAddresses(member) {
			appendAddress(address)
		}
	}
	return addresses, ids
}

// ordinaryAddress lists an unserviced identifier that holds an email or an
// E.164 phone as that address, so it matches the member's own and saved ones.
func ordinaryAddress(identifier ParticipantIdentifierContext) ParticipantIdentifierContext {
	text := cmp.Or(identifier.DisplayValue, identifier.Value)
	kind := ContactAddressKind(identifier.Type)
	if isExactMailbox(text) {
		kind = ContactAddressEmail
	} else if kind != ContactAddressEmail && strings.HasPrefix(text, "+") {
		kind = ContactAddressPhone
	}
	if kind != ContactAddressEmail && kind != ContactAddressPhone {
		return identifier
	}
	normalized, err := NormalizeServiceValue(nil, kind, text)
	if err != nil {
		return identifier
	}
	identifier.Type, identifier.Value, identifier.DisplayValue = string(kind), text, ""
	identifier.ServiceSlug, identifier.NormalizedValue = string(kind), normalized
	return identifier
}

// memberContactAddresses returns a member's own email and phone as addresses.
func memberContactAddresses(member ParticipantIdentityMember) []ParticipantIdentifierContext {
	addresses := []ParticipantIdentifierContext{}
	for _, field := range []struct {
		kind  ContactAddressKind
		value string
	}{{ContactAddressEmail, member.Email}, {ContactAddressPhone, member.Phone}} {
		if field.value == "" {
			continue
		}
		normalized, err := NormalizeServiceValue(nil, field.kind, field.value)
		if err != nil || normalized == "" {
			normalized = string(field.kind) + ":" + field.value
		}
		addresses = append(addresses, ParticipantIdentifierContext{ParticipantID: member.ParticipantID, Type: string(field.kind), Value: field.value, NormalizedValue: normalized, ServiceSlug: string(field.kind)})
	}
	return addresses
}

// A source's participation proves membership, but cannot establish which of
// several values on the same participant came from that source.
func (s *Store) readScopedIdentifiers(ctx context.Context, reader SQLReader, dest *[]ParticipantIdentifierContext, in string, args []any) error {
	sources := sourcescope.IDs(ctx)
	if len(sources) == 0 {
		return nil
	}
	scope := placeholders(len(sources))
	stmt := `WITH members AS (SELECT id,email_address,phone_number FROM participants WHERE id IN (` + in + `)),
    scoped_sources AS (SELECT id FROM sources WHERE id IN (` + scope + `)),
    candidates AS (
        SELECT id AS participant_id,'email' AS kind,email_address AS val FROM members
        UNION ALL SELECT id,'phone',phone_number FROM members
        UNION ALL SELECT participant_id,identifier_type,identifier_value FROM participant_identifiers WHERE participant_id IN (SELECT id FROM members) AND identifier_type IN ('email','phone')
    )
    SELECT o.participant_id,'email',o.normalized_value,TRUE FROM participant_contact_observations o
    WHERE o.source_id IN (SELECT id FROM scoped_sources) AND o.participant_id IN (SELECT id FROM members)
        AND o.address_kind='email' AND o.active_until IS NULL AND o.superseded_at IS NULL AND ` + FullObservationWhere("o") + `
    UNION
    SELECT r.participant_id,'email',r.email_address,TRUE FROM message_recipients r JOIN messages m ON m.id=r.message_id
    WHERE m.source_id IN (SELECT id FROM scoped_sources) AND r.participant_id IN (SELECT id FROM members)
        AND r.email_address<>'' AND ` + LiveMessagesWhere("m", true) + ` AND ` + FullMessageWhere("m") + `
    UNION
    SELECT v.participant_id,v.kind,v.val,FALSE FROM candidates v
    WHERE v.val<>'' AND (v.kind='email' OR EXISTS (
        SELECT 1 FROM participant_contact_observations o
        WHERE o.source_id IN (SELECT id FROM scoped_sources) AND o.participant_id=v.participant_id AND o.address_kind=v.kind
        AND o.active_until IS NULL AND o.superseded_at IS NULL AND ` + FullObservationWhere("o") + `
        AND o.normalized_value=` + strippedPhoneSQL("v.val") + `))
    UNION
    SELECT pi.participant_id,pi.identifier_type,pi.identifier_value,FALSE FROM participant_identifiers pi
    WHERE pi.participant_id IN (SELECT id FROM members) AND pi.identifier_type NOT IN ('email','phone') AND EXISTS (
        SELECT 1 FROM participant_contact_observations identifier_observation
        JOIN sources identifier_source ON identifier_source.id=identifier_observation.source_id
        WHERE identifier_source.id IN (SELECT id FROM scoped_sources) AND ` + fullIdentifierObservationWhere("pi", "identifier_observation", s.IsPostgreSQL()) + `
        AND ` + providerIdentifierEvidenceWhere("pi", s.IsPostgreSQL()) + `)
    ORDER BY 4 DESC,1,2,3`
	var sourceArgs []any
	for _, id := range sources {
		sourceArgs = append(sourceArgs, id)
	}
	rows, err := reader.QueryContext(ctx, s.Rebind(stmt), append(args, sourceArgs...)...)
	if err != nil {
		return fmt.Errorf("read scoped identities: %w", err)
	}
	defer func() { _ = rows.Close() }()
	// Evidence sorts first. Match email with the producer's Unicode casing
	// even on PostgreSQL databases using the C locale.
	type emailKey struct {
		participantID int64
		address       string
	}
	observed := make(map[emailKey]bool)
	for rows.Next() {
		var entry ParticipantIdentifierContext
		var evidence bool
		if err := rows.Scan(&entry.ParticipantID, &entry.Type, &entry.Value, &evidence); err != nil {
			return err
		}
		if entry.Type == "email" {
			key := emailKey{entry.ParticipantID, strings.ToLower(entry.Value)}
			if evidence {
				observed[key] = true
				continue
			}
			if !observed[key] {
				continue
			}
		}
		*dest = append(*dest, entry)
	}
	return rows.Err()
}
