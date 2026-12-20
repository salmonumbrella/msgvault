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
	Version       int      `json:"version"`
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
	SyncRequired bool                `json:"sync_required,omitzero"`
	Items        []BeeperPreviewItem `json:"items"`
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

type previewSource struct {
	id      int64
	network string
	account string
	synced  nullableTimestamp
	failed  bool
}

type previewSnapshot struct {
	sources           map[int64]previewSource
	profile           []PersonContactPoint // Loaded only when no Full direct room matches.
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
	sources, err := readContactLookupRows(ctx, tx, `SELECT src.id,COALESCE(am.value,''),src.identifier,
 src.last_sync_at,
 (srf.source_id IS NOT NULL OR EXISTS(SELECT 1 FROM archive_metadata marker WHERE marker.key='`+beeperReanchorMarkerPrefix+`' || CAST(src.id AS TEXT)))
 FROM sources src LEFT JOIN archive_metadata am ON am.key='`+beeperNetworkPrefix+`' || CAST(src.id AS TEXT)
 LEFT JOIN source_messaging_route_failures srf ON srf.source_id=src.id
 WHERE src.source_type='beeper'`, func(row scanner) (*previewSource, error) {
		var source previewSource
		err := row.Scan(&source.id, &source.network, &source.account, &source.synced, &source.failed)
		return &source, err
	})
	if err != nil {
		return err
	}
	snap.sources = make(map[int64]previewSource, len(sources))
	for _, source := range sources {
		snap.sources[source.id] = source
	}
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
	hasDirect := false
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
		if item.route.ConversationType == "group_chat" || room.metadata.Route != nil && (room.metadata.Route.Merged || room.metadata.Route.ProviderType == "group") {
			continue
		}
		hasDirect = true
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
	snap.rooms = rooms
	if !hasDirect {
		snap.profile, err = s.listPersonContactPointsTx(ctx, tx, snap.person, true)
		return err
	}
	if len(snap.points) > 0 {
		snap.claims, snap.conflicts, _, snap.uncertain, _, err = s.cardDAVParticipantClaimsTx(ctx, tx)
		if err != nil {
			return err
		}
	}
	return nil
}

// A fresh miss covers only the points eligible for that service and account.
// Unknown bridges may still resolve to the requested service on the next sync.
func (s previewSnapshot) needsSync(now time.Time) bool {
	stale := func(src previewSource) bool {
		return src.failed || src.network == "" || !src.synced.Valid || now.Sub(src.synced.Time) > routeEvidenceMaxAge || src.synced.Time.After(now.Add(time.Minute))
	}
	if len(s.profile) == 0 {
		for _, src := range s.sources {
			if stale(src) {
				return true
			}
		}
		return len(s.sources) == 0
	}
	for _, p := range s.profile {
		service := ""
		if p.ServiceSlug != nil {
			service = *p.ServiceSlug
		}
		if !previewSupportsAddress(service, p.AddressKind) || p.ScopeKind != nil && *p.ScopeKind != "account" {
			continue
		}
		covered := false
		for _, src := range s.sources {
			r := MessagingRoute{AccountID: src.account, Network: src.network}
			if r.Network == "" {
				r.Network = service
			}
			if !previewScope(p.ServiceSlug, p.ScopeKind, p.ScopeValue, r) || !previewSupportsAddress(r.Network, p.AddressKind) {
				continue
			}
			if stale(src) {
				return true
			}
			covered = true
		}
		if !covered {
			return true
		}
	}
	return false
}

func previewSupportsAddress(network string, kind ContactAddressKind) bool {
	switch {
	case kind == ContactAddressPhone:
		return network == "" || previewNetwork(network) != "unknown" && network != "wechat"
	case kind == ContactAddressEmail:
		return network == "" || network == "imessage"
	}
	return false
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

const previewActionReview = "review"

type previewDecision struct {
	BeeperPreviewItem

	matches []previewAddress
	current map[previewAddress]bool
}

func (s previewSnapshot) decide(room previewRoom, now time.Time) previewDecision {
	r := room.item.route
	e := room.metadata.Route
	var d previewDecision
	d.Network, d.Action, d.Reason = "unknown", "sync_required", "missing_proof"
	if e == nil {
		return d
	}
	r.Network = e.Network
	d.Network = previewNetwork(r.Network)
	if e.Merged || e.ProviderType == "group" || r.ConversationType == "group_chat" {
		d.Action, d.Reason = previewActionReview, "not_direct"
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
		d.Action, d.Reason = previewActionReview, "unsupported_network"
		return d
	}
	proof := e.BeeperPeer
	if s.sources[r.SourceID].network != e.Network || proof == nil || proof.Version != 1 || len(proof.PeerRef) != 64 || !e.SelfParticipantIDsComplete {
		return d
	}
	others := 0
	for _, id := range room.roster {
		if !slices.Contains(e.SelfParticipantIDs, id) {
			others++
		}
	}
	if others != 1 || proof.ParticipantID != room.participant || !slices.Contains(room.roster, room.participant) || slices.Contains(e.SelfParticipantIDs, room.participant) {
		d.Action, d.Reason = previewActionReview, "ambiguous_peer"
		return d
	}
	current := map[previewAddress]bool{}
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
		ref := e.BeeperAddressReference(room.participant, *o.ProviderUserID, key.kind, key.value)
		if ref == "" || !slices.Contains(proof.AddressRefs, ref) {
			continue
		}
		current[key] = true
		trusted, shared := s.addressOwnership(key, r)
		conflict = conflict || shared
		if trusted && previewSupportsAddress(r.Network, key.kind) {
			d.matches = append(d.matches, key)
		}
	}
	if len(current) == len(proof.AddressRefs) {
		d.current = current
	}
	switch {
	case conflict:
		d.Action, d.Reason = previewActionReview, "ownership_conflict"
	case d.current == nil:
		d.Reason = "observation_missing"
	case room.owner == s.person && len(d.matches) > 0:
		d.Action, d.Reason = "already_linked", "same_owner"
	case room.owner == s.person || r.Network == "wechat":
		d.Action, d.Reason = previewActionReview, "binding_required"
	case len(d.matches) > 0:
		d.Action, d.Reason = "propose_link", "exact_address"
	default:
		d.Action, d.Reason = previewActionReview, "no_trusted_match"
	}
	return d
}

// An address may support different networks. Within one network, two
// accounts or two peers are ambiguous even on the last row.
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
		if r.ConversationType != string(MessageExportConversationDirectChat) {
			continue
		}
		peers[peerKey{r.SourceID, room.participant}]++
		if e := room.metadata.Route; e != nil && e.BeeperPeer != nil {
			refs[e.BeeperPeer.PeerRef]++
		}
		// A complete proof supersedes retained addresses. Without one,
		// every observation still competes with other rooms.
		seen := make(map[addressKey]bool)
		for _, o := range room.observations {
			if o.ServiceSlug == nil {
				continue
			}
			r.Network = *o.ServiceSlug
			key := addressKey{r.Network, previewAddress{o.AddressKind, o.NormalizedValue}}
			if d.current != nil && !d.current[key.address] {
				continue
			}
			if !seen[key] && previewScope(o.ServiceSlug, o.ScopeKind, o.ScopeValue, r) {
				seen[key] = true
				matches[key]++
			}
		}
	}
	result := &BeeperPreview{Items: []BeeperPreviewItem{}}
	if s.profile != nil {
		result.SyncRequired = s.needsSync(now)
	}
	for i, d := range decisions {
		room := s.rooms[i]
		r := room.item.route
		if i > 0 && s.rooms[i-1].item.route.ConversationID == r.ConversationID {
			continue
		}
		if rooms[r.ConversationID] > 1 {
			d.Action, d.Reason = previewActionReview, "ambiguous_peer"
		}
		if d.Action == "propose_link" || d.Action == "already_linked" {
			if peers[peerKey{r.SourceID, room.participant}] > 1 || refs[room.metadata.Route.BeeperPeer.PeerRef] > 1 {
				d.Action, d.Reason = previewActionReview, "repeated_peer"
			}
			for _, key := range d.matches {
				if matches[addressKey{d.Network, key}] > 1 {
					d.Action, d.Reason = previewActionReview, "ambiguous_address"
				}
			}
		}
		d.Ordinal = len(result.Items) + 1
		result.Items = append(result.Items, d.BeeperPreviewItem)
	}
	return result
}
