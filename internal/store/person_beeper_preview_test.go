package store_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestBeeperPreviewEvidenceAndPolicy(t *testing.T) {
	network := "signal"
	st := storetest.New(t).Store
	ctx := t.Context()
	person, _ := messagingPerson(t, st, "target")
	id, err := st.EnsureParticipantByIdentifier("beeper", "synthetic-peer", "Fixture")
	require.NoError(t, err)
	src, conv := messagingConversation(t, st, "account", "room", "direct_chat", id)
	require.NoError(t, st.SetConversationPolicyOverride(ctx, src, "room", conversationpolicy.Full))
	require.NoError(t, st.SetBeeperRouteAccountContext(ctx, src, "", network))
	kind, value := store.ContactAddressPhone, "+12025550123"
	_, err = st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{AddressKind: kind, OriginalValue: value, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	native := store.ProviderIdentityKey(network, "account", "account", "peer")
	_, err = st.RecordContactObservationContext(ctx, id, store.ParticipantContactObservationInput{
		SourceID: &src, ConversationID: &conv, AddressKind: kind, OriginalValue: value, ServiceSlug: &network, ProviderUserID: &native,
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation},
	})
	require.NoError(t, err)
	preview := func(want string) {
		result, err := st.PreviewBeeperContext(ctx, person.VCardUID)
		require.NoError(t, err)
		require.Len(t, result.Items, 1)
		assert.Equal(t, want, result.Items[0].Action, result.Items)
	}
	e := store.MessagingRouteEvidence{ChatID: "room", AccountID: "account", Network: network, ProviderType: "single", ObservedAt: time.Now().UTC(), MembershipComplete: true, ParticipantIDs: []int64{id}}
	save := func() { require.NoError(t, st.SetConversationMessagingRouteEvidence(ctx, conv, e)) }
	save()
	preview("sync_required")
	e.BeeperPeer = &store.BeeperPeerProof{Version: 1, ParticipantID: id, PeerRef: store.BeeperPeerReference(native), AddressRefs: []string{e.BeeperAddressReference(id, native, kind, value)}}
	save()
	preview("propose_link")
	e.BeeperPeer.AddressRefs = append(e.BeeperPeer.AddressRefs, e.BeeperAddressReference(id, native, store.ContactAddressEmail, "uncaptured@example.test"))
	save()
	preview("sync_required")
	e.BeeperPeer.AddressRefs = e.BeeperPeer.AddressRefs[:1]
	e.ObservedAt = time.Now().Add(-8 * 24 * time.Hour)
	save()
	preview("sync_required")
	e.ObservedAt = time.Now()
	e.ParticipantIDs = []int64{id, id + 100}
	save()
	preview("sync_required")
	e.ParticipantIDs = []int64{id}
	e.SelfParticipantIDs = []int64{id}
	save()
	preview("review")
	e.SelfParticipantIDs = nil
	save()
	linked, _, err := st.CreatePersonFromParticipant(id)
	require.NoError(t, err)
	require.NoError(t, st.SetConversationPolicyOverride(ctx, src, "room", conversationpolicy.Cold))
	for _, uid := range []string{linked.VCardUID, person.VCardUID} {
		result, err := st.PreviewBeeperContext(ctx, uid)
		require.NoError(t, err)
		assert.Empty(t, result.Items)
	}
}

func TestBeeperPreviewCompleteSnapshot(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	person, peer := messagingPerson(t, st, "bound")
	for i := range 101 {
		value := fmt.Sprintf("peer%03d@example.test", i)
		_, err := st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{AddressKind: store.ContactAddressEmail, OriginalValue: value, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser, Ordinal: &i}})
		require.NoError(t, err)
		account := fmt.Sprintf("account-%d", i)
		network, participant := "wechat", peer
		if i == 100 {
			network = "imessage"
			participant, err = st.EnsureParticipantByIdentifier("beeper", "last-peer", "Fixture")
			require.NoError(t, err)
		}
		src, id := messagingConversation(t, st, account, "room", "direct_chat", participant)
		require.NoError(t, st.SetConversationPolicyOverride(ctx, src, "room", conversationpolicy.Full))
		require.NoError(t, st.SetBeeperRouteAccountContext(ctx, src, "", network))
		native := store.ProviderIdentityKey(network, "account", account, "native")
		e := store.MessagingRouteEvidence{ChatID: "room", AccountID: account, Network: network, ProviderType: "single", ObservedAt: time.Now().UTC(), MembershipComplete: true, ParticipantIDs: []int64{participant}, BeeperPeer: &store.BeeperPeerProof{Version: 1, ParticipantID: participant, PeerRef: store.BeeperPeerReference(native)}}
		if i == 100 {
			_, err = st.RecordContactObservationContext(ctx, participant, store.ParticipantContactObservationInput{
				SourceID: &src, ConversationID: &id, AddressKind: store.ContactAddressEmail, OriginalValue: value, ServiceSlug: &network, ProviderUserID: &native,
				Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceArchiveObservation},
			})
			require.NoError(t, err)
			e.BeeperPeer.AddressRefs = []string{e.BeeperAddressReference(participant, native, store.ContactAddressEmail, value)}
		}
		require.NoError(t, st.SetConversationMessagingRouteEvidence(ctx, id, e))
	}
	_, unrelated := messagingPerson(t, st, "unrelated")
	src, _ := messagingConversation(t, st, "other", "unrelated", "direct_chat", unrelated)
	require.NoError(t, st.SetConversationPolicyOverride(ctx, src, "unrelated", conversationpolicy.Full))
	result, err := st.PreviewBeeperContext(ctx, person.VCardUID)
	require.NoError(t, err)
	require.Len(t, result.Items, 101)
	for i, item := range result.Items[:100] {
		assert.Equal(t, store.BeeperPreviewItem{Ordinal: i + 1, Network: "wechat", Action: "review", Reason: "binding_required"}, item)
	}
	assert.Equal(t, store.BeeperPreviewItem{Ordinal: 101, Network: "imessage", Action: "propose_link", Reason: "exact_address"}, result.Items[100])
}

func TestBeeperPreviewEmptySnapshot(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	person, bound := messagingPerson(t, st, "target")
	check := func(want bool, reasons ...string) {
		t.Helper()
		result, err := st.PreviewBeeperContext(ctx, person.VCardUID)
		require.NoError(t, err)
		require.Len(t, result.Items, len(reasons))
		for i, reason := range reasons {
			assert.Equal(t, reason, result.Items[i].Reason)
		}
		assert.Equal(t, want, result.SyncRequired)
	}
	setSync := func(id int64, age time.Duration) {
		t.Helper()
		_, err := st.DB().ExecContext(ctx, st.Rebind("UPDATE sources SET last_sync_at=? WHERE id=?"), time.Now().UTC().Add(-age), id)
		require.NoError(t, err)
	}
	add := func(kind store.ContactAddressKind, service, value string) {
		t.Helper()
		_, err := st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{
			AddressKind: kind, OriginalValue: value, ServiceSlug: &service,
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
		})
		require.NoError(t, err)
	}

	const expired = 8 * 24 * time.Hour
	check(true)
	_, peer := messagingPerson(t, st, "unrelated")
	src, _ := messagingConversation(t, st, "other", "room", "direct_chat", peer)
	check(true)
	require.NoError(t, st.SetBeeperRouteAccountContext(ctx, src, "", "signal"))
	check(false)
	setSync(src, expired)
	check(true)
	add(store.ContactAddressUsername, "x", "@fixture")
	check(false)
	setSync(src, 0)
	check(false)

	add(store.ContactAddressPhone, "signal", "+12025550123")
	check(false)
	other, _ := messagingConversation(t, st, "unrelated", "other-room", "direct_chat", peer)
	require.NoError(t, st.SetBeeperRouteAccountContext(ctx, other, "", "whatsapp"))
	setSync(src, expired)
	check(true)
	setSync(src, 0)
	setSync(other, expired)
	check(false)
	messagingConversation(t, st, "unrelated", "hidden", "direct_chat", bound)
	require.NoError(t, st.SetConversationPolicyOverride(ctx, other, "hidden", conversationpolicy.Cold))
	setSync(other, expired)
	check(false)

	add(store.ContactAddressPhone, "whatsapp", "+12025550124")
	check(true)
	setSync(other, 0)
	check(false)
	require.NoError(t, st.SetBeeperRouteAccountContext(ctx, src, "", "telegram"))
	check(true) // WhatsApp is fresh but cannot cover the missing Signal account.
	require.NoError(t, st.SetBeeperRouteAccountContext(ctx, src, "", "signal"))
	check(false)

	messagingConversation(t, st, "unrelated", "group", "group_chat", bound)
	require.NoError(t, st.SetConversationPolicyOverride(ctx, other, "group", conversationpolicy.Full))
	setSync(src, expired)
	check(true, "not_direct")
	setSync(src, 0)
	check(false, "not_direct")
}
