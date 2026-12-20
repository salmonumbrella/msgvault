package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"slices"
	"strings"
	"time"
)

// BeeperPeerProof ties the current verified direct roster to separately
// captured observations. Neither raw peer IDs nor addresses are copied.
type BeeperPeerProof struct {
	ParticipantID int64    `json:"participant_id"`
	PeerRef       string   `json:"peer_ref"`
	AddressRefs   []string `json:"address_refs"`
}

func BeeperPeerReference(provider string) string {
	sum := sha256.Sum256([]byte(provider))
	return hex.EncodeToString(sum[:])
}

func (e MessagingRouteEvidence) BeeperAddressReference(id int64, provider string, kind ContactAddressKind, value string) string {
	data, err := json.Marshal([]any{e.AccountID, e.Network, e.ChatID, id, provider, kind, value})
	if err != nil {
		return ""
	}
	return BeeperPeerReference(string(data))
}

type BeeperPreview struct {
	Items []BeeperPreviewItem `json:"items"`
}

type BeeperPreviewItem struct {
	Ordinal int    `json:"ordinal"`
	Network string `json:"network"`
	Action  string `json:"action" enum:"propose_link,already_linked,review,sync_required"`
	Reason  string `json:"reason"`
}

type previewAddress = cardDAVParticipantAddress

type previewRoom struct {
	item               archivedMessagingRoute
	metadata           routeMetadata
	roster             []int64
	participant, owner int64
	observations       []ParticipantContactObservation
}

type previewSnapshot struct {
	person            int64
	rooms             []previewRoom
	points            map[previewAddress][]PersonContactPoint
	claims, conflicts map[previewAddress]cardDAVPersonSet
	uncertain         map[int64]cardDAVUncertainKinds
}

// PreviewBeeperContext exhausts the relevant observations and rooms inside
// one read transaction. No endpoint page limit is a completeness signal.
func (s *Store) PreviewBeeperContext(ctx context.Context, uid string) (*BeeperPreview, error) {
	if err := ValidatePersonMessagingRouteQuery(PersonMessagingRouteQuery{PersonUID: uid}); err != nil {
		return nil, err
	}
	snapshot := previewSnapshot{points: make(map[previewAddress][]PersonContactPoint)}
	now := time.Now().UTC()
	err := s.withReadSnapshotContext(ctx, func(tx *loggedTx) error {
		var page PersonMessagingRoutesPage
		if err := resolveMessagingPersonTx(ctx, tx, uid, &page); err != nil {
			return err
		}
		snapshot.person = page.PersonID
		return s.readBeeperPreview(ctx, tx, &snapshot)
	})
	if err != nil {
		if errors.Is(err, ErrPersonNotFound) || errors.Is(err, ErrPersonUIDGone) {
			return nil, err
		}
		return nil, errors.New("beeper preview unavailable")
	}
	return planBeeperPreview(snapshot, now), nil
}

// Scope the expensive metadata and roster reads to exact contact matches
// and existing bindings. Expand the peer within this source even when
// another room did not supply the address.
func (s *Store) readBeeperPreview(ctx context.Context, tx *loggedTx, snap *previewSnapshot) error {
	const active = `o.active_until IS NULL AND o.superseded_at IS NULL`
	query := `WITH matched AS (
 SELECT o.source_id,o.participant_id,o.provider_user_id
 FROM person_contact_points p JOIN participant_contact_observations o
 ON o.address_kind=p.address_kind AND o.normalized_value=p.normalized_value
 JOIN sources src ON src.id=o.source_id AND src.source_type='beeper'
 WHERE p.person_id=? AND p.active_until IS NULL AND p.superseded_at IS NULL
 AND (p.service_id IS NULL OR p.service_id=o.service_id)
 AND (p.scope_kind IS NULL OR (p.scope_kind='account' AND p.scope_value=src.identifier))
 AND p.address_kind IN ('phone','email') AND ` + active + ` AND ` + FullObservationWhere("o") + `
 ), peers AS (
 SELECT source_id,participant_id FROM matched
 UNION SELECT o.source_id,o.participant_id FROM participant_contact_observations o
 JOIN matched m ON o.source_id=m.source_id AND o.provider_user_id=m.provider_user_id
 WHERE ` + active + ` AND ` + FullObservationWhere("o") + `
 )
 SELECT c.id,cp.participant_id,COALESCE(pp.person_id,0)
 FROM conversations c JOIN sources src ON src.id=c.source_id
 JOIN conversation_participants cp ON cp.conversation_id=c.id AND cp.left_at IS NULL
 LEFT JOIN person_participants pp ON pp.participant_id=cp.participant_id
 LEFT JOIN peers m ON m.source_id=c.source_id AND m.participant_id=cp.participant_id
 WHERE src.source_type='beeper' AND (pp.person_id=? OR m.participant_id IS NOT NULL)
 AND ` + FullConversationWhere("c") + ` ORDER BY c.id,cp.participant_id`
	rooms, err := readContactLookupRows(ctx, tx, query, func(row scanner) (*previewRoom, error) {
		var room previewRoom
		err := row.Scan(&room.item.route.ConversationID, &room.participant, &room.owner)
		return &room, err
	}, snap.person, snap.person)
	if err != nil {
		return err
	}
	for i := range rooms {
		room := &rooms[i]
		id := room.item.route.ConversationID
		item, err := scanArchivedMessagingRoute(tx.QueryRowContext(ctx, s.messagingRouteSelectSQL()+" WHERE c.id=?", id))
		if err != nil {
			return err
		}
		room.item = *item
		if err := json.Unmarshal([]byte(item.metadata), &room.metadata); err != nil {
			room.metadata = routeMetadata{}
		}
		room.roster, _, err = messagingRoster(ctx, tx, id, snap.person)
		if err != nil {
			return err
		}
		room.observations, err = readContactLookupRows(ctx, tx, participantObservationSelect+`
    JOIN participant_contact_observation_conversations edge ON edge.observation_id=o.id
    WHERE edge.conversation_id=? AND o.source_id=? AND o.participant_id=? AND `+active+` AND `+FullObservationWhere("o")+`
    ORDER BY o.id`, scanParticipantObservation, id, item.route.SourceID, room.participant)
		if err != nil {
			return err
		}
		for _, o := range room.observations {
			if o.AddressKind != ContactAddressPhone && o.AddressKind != ContactAddressEmail {
				continue
			}
			key := previewAddress{o.AddressKind, o.NormalizedValue}
			if _, ok := snap.points[key]; ok {
				continue
			}
			points, err := activeContactOwnersTx(ctx, tx, key.kind, key.value)
			if err != nil {
				return err
			}
			snap.points[key] = points
		}
	}
	if len(snap.points) > 0 {
		snap.claims, snap.conflicts, _, snap.uncertain, _, err = s.cardDAVParticipantClaimsTx(ctx, tx)
		if err != nil {
			return err
		}
	}
	snap.rooms = rooms
	return nil
}

func previewNetwork(network string) string {
	switch network {
	case "whatsapp", "signal", "telegram", "imessage", "wechat":
		return network
	default:
		return "unknown"
	}
}

func previewScope(service, kind, value *string, r MessagingRoute) bool {
	if service != nil && *service != r.Network {
		return false
	}
	if kind == nil {
		return value == nil
	}
	return *kind == "account" && value != nil && *value == r.AccountID
}

func (s previewSnapshot) addressOwnership(key previewAddress, r MessagingRoute) (trusted, conflict bool) {
	_, retained := s.claims[key][s.person]
	if len(s.conflicts[key]) > 0 || len(s.claims[key]) > 1 || len(s.claims[key]) == 1 && !retained {
		return false, true
	}
	for _, p := range s.points[key] {
		if !previewScope(p.ServiceSlug, p.ScopeKind, p.ScopeValue, r) {
			continue
		}
		if p.PersonID != s.person {
			return false, true
		}
		if key.kind == ContactAddressPhone && !strings.HasPrefix(strings.TrimSpace(p.OriginalValue), "+") {
			continue
		}
		normalized, ok := cardDAVParticipantAddressValue(key.kind, p.OriginalValue)
		if !ok || normalized != key {
			continue
		}
		if p.Envelope.Source == ProvenanceUser || p.Envelope.Source == ProvenanceCardDAVImport && retained && !s.uncertain[s.person][key.kind] {
			trusted = true
		}
	}
	return trusted, false
}

type previewDecision struct {
	BeeperPreviewItem
	matches []previewAddress
}

func (s previewSnapshot) decide(room previewRoom, now time.Time) previewDecision {
	r := room.item.route
	e := room.metadata.Route
	d := previewDecision{BeeperPreviewItem: BeeperPreviewItem{Network: "unknown", Action: "sync_required", Reason: "missing_proof"}}
	if e == nil {
		return d
	}
	r.Network = e.Network
	d.Network = previewNetwork(r.Network)
	if e.Merged || e.ProviderType == "group" || r.ConversationType == "group_chat" {
		d.Action, d.Reason = "review", "not_direct"
		return d
	}
	checkRouteBindings(&r, e)
	checkRouteRoster(&r, e, room.roster)
	checkRouteFreshness(&r, e, now)
	appendRouteSourceReasons(&r, &room.item, now)
	if len(r.Reasons) != 0 || room.metadata.MemberCountUnknown || r.AccountID == "" || r.SourceLastSyncAt.After(now.Add(time.Minute)) {
		d.Reason = "incomplete_or_stale"
		return d
	}
	if d.Network == "unknown" {
		d.Action, d.Reason = "review", "unsupported_network"
		return d
	}
	proof := e.BeeperPeer
	if proof == nil || len(proof.PeerRef) != 64 || !e.SelfParticipantIDsComplete {
		return d
	}
	others := 0
	for _, id := range room.roster {
		if !slices.Contains(e.SelfParticipantIDs, id) {
			others++
		}
	}
	if others != 1 || proof.ParticipantID != room.participant || !slices.Contains(room.roster, room.participant) || slices.Contains(e.SelfParticipantIDs, room.participant) {
		d.Action, d.Reason = "review", "ambiguous_peer"
		return d
	}
	supported := map[string]bool{}
	conflict := room.owner != 0 && room.owner != s.person
	for _, o := range room.observations {
		if o.AddressKind != ContactAddressPhone && o.AddressKind != ContactAddressEmail {
			continue
		}
		if !previewScope(o.ServiceSlug, o.ScopeKind, o.ScopeValue, r) || o.ServiceSlug == nil || o.ProviderUserID == nil || o.Envelope.Source != ProvenanceArchiveObservation {
			continue
		}
		if BeeperPeerReference(*o.ProviderUserID) != proof.PeerRef {
			conflict = true
			continue
		}
		key := previewAddress{o.AddressKind, o.NormalizedValue}
		trusted, shared := s.addressOwnership(key, r)
		conflict = conflict || shared
		ref := e.BeeperAddressReference(room.participant, *o.ProviderUserID, key.kind, key.value)
		if ref == "" || !slices.Contains(proof.AddressRefs, ref) {
			continue
		}
		supported[ref] = true
		if trusted && r.Network != "wechat" && (key.kind == ContactAddressPhone || r.Network == "imessage") {
			d.matches = append(d.matches, key)
		}
	}
	switch {
	case conflict:
		d.Action, d.Reason = "review", "ownership_conflict"
	case len(supported) != len(proof.AddressRefs):
		d.Reason = "observation_missing"
	case room.owner == s.person:
		d.Action, d.Reason = "already_linked", "same_owner"
	case r.Network == "wechat":
		d.Action, d.Reason = "review", "binding_required"
	case len(d.matches) > 0:
		d.Action, d.Reason = "propose_link", "exact_address"
	default:
		d.Action, d.Reason = "review", "no_trusted_match"
	}
	return d
}

// An address may support different networks. Within one network, two
// eligible accounts or two peers are ambiguous even on the last row.
func planBeeperPreview(s previewSnapshot, now time.Time) *BeeperPreview {
	type peerKey struct{ source, participant int64 }
	type addressKey struct {
		network string
		address previewAddress
	}
	peers := map[peerKey]int{}
	refs := map[string]int{}
	matches := map[addressKey]int{}
	rooms := map[int64]int{}
	decisions := make([]previewDecision, len(s.rooms))
	for i, room := range s.rooms {
		r := room.item.route
		d := s.decide(room, now)
		decisions[i] = d
		rooms[r.ConversationID]++
		if r.ConversationType != "direct_chat" {
			continue
		}
		peers[peerKey{r.SourceID, room.participant}]++
		if e := room.metadata.Route; e != nil && e.BeeperPeer != nil {
			refs[e.BeeperPeer.PeerRef]++
		}
		for _, key := range d.matches {
			matches[addressKey{d.Network, key}]++
		}
	}
	result := &BeeperPreview{Items: []BeeperPreviewItem{}}
	for i, d := range decisions {
		room := s.rooms[i]
		r := room.item.route
		if i > 0 && s.rooms[i-1].item.route.ConversationID == r.ConversationID {
			continue
		}
		if rooms[r.ConversationID] > 1 {
			d.Action, d.Reason = "review", "ambiguous_peer"
		}
		if d.Action == "propose_link" {
			if peers[peerKey{r.SourceID, room.participant}] > 1 || refs[room.metadata.Route.BeeperPeer.PeerRef] > 1 {
				d.Action, d.Reason = "review", "repeated_peer"
			}
			for _, key := range d.matches {
				if matches[addressKey{d.Network, key}] > 1 {
					d.Action, d.Reason = "review", "ambiguous_address"
				}
			}
		}
		d.Ordinal = len(result.Items) + 1
		result.Items = append(result.Items, d.BeeperPreviewItem)
	}
	return result
}
