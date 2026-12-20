package store

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBeeperPreviewPlannerAmbiguity(t *testing.T) {
	now := time.Now().UTC()
	key := previewAddress{ContactAddressPhone, "+12025550123"}
	point := PersonContactPoint{PersonID: 1, AddressKind: key.kind, OriginalValue: key.value, NormalizedValue: key.value, Envelope: ValueEnvelope{Source: ProvenanceUser}}
	network := "signal"
	room := func(id int64, account, native string) previewRoom {
		provider := ProviderIdentityKey(network, "account", account, native)
		e := &MessagingRouteEvidence{ChatID: "room", Network: network, AccountID: account, ProviderType: "single", ObservedAt: now, MembershipComplete: true, ParticipantIDs: []int64{id}, SelfParticipantIDsComplete: true}
		e.BeeperPeer = &BeeperPeerProof{Version: 1, ParticipantID: id, PeerRef: BeeperPeerReference(provider), AddressRefs: []string{e.BeeperAddressReference(id, provider, key.kind, key.value)}}
		route := MessagingRoute{ConversationID: id, ProviderChatID: e.ChatID, AccountID: account, SourceID: id, SourceType: "beeper", ConversationType: "direct_chat", SourceLastSyncAt: &now}
		o := ParticipantContactObservation{ParticipantID: id, ServiceSlug: &network, ProviderUserID: &provider, AddressKind: key.kind, OriginalValue: key.value, NormalizedValue: key.value, Envelope: ValueEnvelope{Source: ProvenanceArchiveObservation}}
		return previewRoom{item: archivedMessagingRoute{route: route}, participant: id, metadata: routeMetadata{Route: e}, roster: []int64{id}, observations: []ParticipantContactObservation{o}}
	}
	for _, tc := range []struct {
		name string
		edit func(*previewSnapshot)
		want string
	}{
		{"one", func(*previewSnapshot) {}, "propose_link"},
		{"other account", func(s *previewSnapshot) { s.rooms = append(s.rooms, room(2, "other", "peer")) }, "review"},
		{"incomplete second account", func(s *previewSnapshot) {
			other := room(2, "other", "peer")
			other.metadata.Route.BeeperPeer = nil
			s.rooms = append(s.rooms, other)
		}, "review"},
		{"unsupported proof", func(s *previewSnapshot) { s.rooms[0].metadata.Route.BeeperPeer.Version++ }, "sync_required"},
		{"unversioned proof", func(s *previewSnapshot) { s.rooms[0].metadata.Route.BeeperPeer.Version = 0 }, "sync_required"},
		{"repeated bound peer", func(s *previewSnapshot) {
			s.rooms[0].owner = 1
			s.rooms = append(s.rooms, room(2, "account", "peer"))
		}, "review"},
		{"repeated peer", func(s *previewSnapshot) {
			other := room(2, "account", "peer")
			other.metadata.Route.BeeperPeer.AddressRefs = nil
			other.observations = nil
			s.rooms = append(s.rooms, other)
		}, "review"},
		{"foreign binding", func(s *previewSnapshot) { s.rooms[0].owner = 2 }, "review"},
		{"already linked", func(s *previewSnapshot) { s.rooms[0].owner = 1 }, "already_linked"},
		{"group", func(s *previewSnapshot) { s.rooms[0].metadata.Route.ProviderType = "group" }, "review"},
		{"stale source", func(s *previewSnapshot) { s.rooms[0].item.sourceFailure = "account_not_connected" }, "sync_required"},
		{"interrupted capture", func(s *previewSnapshot) { s.rooms[0].observations = nil }, "sync_required"},
		{"wrong peer", func(s *previewSnapshot) { s.rooms[0].observations[0].ProviderUserID = new("different") }, "review"},
		{"foreign card", func(s *previewSnapshot) { s.claims = map[previewAddress]cardDAVPersonSet{key: {2: {}}} }, "review"},
		{"conflicted card", func(s *previewSnapshot) { s.conflicts = map[previewAddress]cardDAVPersonSet{key: {1: {}}} }, "review"},
		{"unretained import", func(s *previewSnapshot) { s.points[key][0].Envelope.Source = ProvenanceCardDAVImport }, "review"},
		{"retained import", func(s *previewSnapshot) {
			s.points[key][0].Envelope.Source = ProvenanceCardDAVImport
			s.claims = map[previewAddress]cardDAVPersonSet{key: {1: {}}}
		}, "propose_link"},
		{"other service", func(s *previewSnapshot) {
			other := point
			other.PersonID = 2
			other.ServiceSlug = new("telegram")
			s.points[key] = append(s.points[key], other)
		}, "propose_link"},
		{"account conflict", func(s *previewSnapshot) {
			other := point
			other.PersonID = 2
			other.ScopeKind = new("account")
			other.ScopeValue = new("account")
			s.points[key] = append(s.points[key], other)
		}, "review"},
		{"late conflict", func(s *previewSnapshot) {
			for i := range 100 {
				other := room(int64(i+2), "other", "unrelated")
				other.item.route.ConversationType = "group_chat"
				s.rooms = append(s.rooms, other)
			}
			s.rooms = append(s.rooms, room(102, "other", "different"))
		}, "review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := previewSnapshot{sources: map[int64]previewSource{1: {network: network}, 2: {network: network}}, person: 1, points: map[previewAddress][]PersonContactPoint{key: {point}}, rooms: []previewRoom{room(1, "account", "peer")}}
			tc.edit(&snap)
			result := planBeeperPreview(snap, now)
			require.NotEmpty(t, result.Items)
			assert.Equal(t, tc.want, result.Items[0].Action, result.Items[0])
			assert.Equal(t, result, planBeeperPreview(snap, now))
		})
	}
}
