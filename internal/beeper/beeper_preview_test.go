package beeper

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/conversationpolicy"
	"go.kenn.io/msgvault/internal/store"
)

func previewChat() *fakeChat {
	return &fakeChat{ID: "!room:example.test", AccountID: "signal", Network: "Signal", Title: "Synthetic", Type: "single",
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@signal_peer:example.test", "providerID": "native-peer", "phoneNumber": "+12025550123", "isSelf": false, "isPending": false, "isNetworkBot": false, "cannotMessage": false},
		}}
}

func TestBeeperPreviewOfflineAfterImport(t *testing.T) {
	for _, network := range []string{"signal", "whatsapp", "telegram", "imessage", "wechat"} {
		t.Run(network, func(t *testing.T) { checkPreviewImport(t, network) })
	}
}

func previewImporter(t *testing.T, f *fakeBeeper, network string) (*Importer, *store.Store) {
	t.Helper()
	imp, st := newHandlerTestImporter(t, f)
	provider := f.handler()
	imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/accounts/"+network {
			require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"accountID": network, "bridge": map[string]string{"type": network}, "status": "connected"}))
			return
		}
		provider(w, r)
	})
	return imp, st
}

func TestBeeperPreviewReassignedPhone(t *testing.T) {
	f := newFakeBeeper(t)
	first := previewChat()
	f.addChat(first)
	imp, st := previewImporter(t, f, "signal")
	ctx := t.Context()
	syncChats := func() {
		t.Helper()
		_, err := imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true, Full: true})
		require.NoError(t, err)
	}
	syncChats()
	first.Participants[1]["phoneNumber"] = "+12025550124"
	second := previewChat()
	second.ID = "!second:example.test"
	second.Participants[1]["id"] = "@signal_second:example.test"
	second.Participants[1]["providerID"] = "second-peer"
	f.addChat(second)
	syncChats()
	imp.client.http.Transport = handlerTransport(func(http.ResponseWriter, *http.Request) { assert.Fail(t, "unexpected provider call") })

	owner := func(email, phone string) string {
		t.Helper()
		id, err := st.EnsureParticipantByIdentifier("email", email, "Fixture")
		require.NoError(t, err)
		person, _, err := st.CreatePersonFromParticipant(id)
		require.NoError(t, err)
		_, err = st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{
			AddressKind: store.ContactAddressPhone, OriginalValue: phone, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
		})
		require.NoError(t, err)
		return person.VCardUID
	}
	firstUID := owner("first@example.test", "+12025550124")
	secondUID := owner("second@example.test", "+12025550123")
	for i, uid := range []string{firstUID, secondUID} {
		page, err := st.PreviewBeeperContext(ctx, uid)
		require.NoError(t, err)
		var proposed []int
		for _, item := range page.Items {
			if item.Action == "propose_link" {
				proposed = append(proposed, item.Ordinal)
			}
		}
		require.Equal(t, []int{i + 1}, proposed, page.Items)
	}
}

func checkPreviewImport(t *testing.T, network string) {
	f := newFakeBeeper(t)
	chat := previewChat()
	chat.AccountID, chat.Network = network, network
	peer := chat.Participants[1]
	peer["id"] = "@" + network + "_peer:example.test"
	kind, value := store.ContactAddressPhone, "+1 202 555 0123"
	if network == "imessage" {
		delete(peer, "phoneNumber")
		peer["email"] = "peer@example.test"
		kind, value = store.ContactAddressEmail, "peer@example.test"
	}
	f.addChat(chat)
	imp, st := previewImporter(t, f, network)
	ctx := t.Context()
	_, err := imp.Import(ctx, ImportOptions{AccountID: network, NoMedia: true})
	require.NoError(t, err)
	imp.client.http.Transport = handlerTransport(func(http.ResponseWriter, *http.Request) { assert.Fail(t, "unexpected provider call") })
	pid, err := st.EnsureParticipantByIdentifier("email", "synthetic@example.test", "Fixture")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipant(pid)
	require.NoError(t, err)
	add := func(personID int64) {
		_, err := st.AddPersonContactPointContext(ctx, personID, store.PersonContactPointInput{AddressKind: kind, OriginalValue: value, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
		require.NoError(t, err)
	}
	add(person.ID)
	check := func(action string) {
		page, err := st.PreviewBeeperContext(ctx, person.VCardUID)
		require.NoError(t, err)
		require.Len(t, page.Items, 1)
		require.Equal(t, action, page.Items[0].Action, page.Items)
		data, err := json.Marshal(page)
		require.NoError(t, err)
		for _, s := range []string{"native-peer", "202555", chat.ID, person.VCardUID, "Synthetic", "example.test"} {
			assert.NotContains(t, string(data), s)
		}
	}
	before, err := st.GetPersonMessagingRoutesContext(ctx, store.PersonMessagingRouteQuery{PersonUID: person.VCardUID})
	require.NoError(t, err)
	require.Empty(t, before.Routes.Items)
	if network == "wechat" {
		check("review")
		return
	}
	check("propose_link")
	if network != "signal" {
		return
	}
	check("propose_link")
	after, err := st.GetPersonMessagingRoutesContext(ctx, store.PersonMessagingRouteQuery{PersonUID: person.VCardUID})
	require.NoError(t, err)
	assert.Equal(t, before.Routes, after.Routes)
	assert.Equal(t, before.ContactPoints, after.ContactPoints)
	offline := imp.client.http.Transport
	for _, state := range []struct{ status, network, want string }{
		{"connecting", "signal", "sync_required"},
		{"backfilling", "signal", "sync_required"},
		{"connected", "telegram", "sync_required"},
		{"connected", "signal", "propose_link"},
	} {
		readAccount := false
		imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/accounts/signal" {
				readAccount = true
				require.NoError(t, json.NewEncoder(w).Encode(map[string]any{"accountID": "signal", "bridge": map[string]string{"type": state.network}, "status": state.status}))
				return
			}
			assert.Fail(t, "limited sync unexpectedly visited a room")
		})
		_, err = imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true, ShouldStop: func() bool { return readAccount }})
		require.NoError(t, err)
		require.True(t, readAccount)
		imp.client.http.Transport = offline
		check(state.want)
	}
	otherID, err := st.EnsureParticipantByIdentifier("email", "other@example.test", "Other")
	require.NoError(t, err)
	other, _, err := st.CreatePersonFromParticipant(otherID)
	require.NoError(t, err)
	add(other.ID)
	check("review")
}

func TestBeeperPreviewSecondReadVeto(t *testing.T) {
	for _, flag := range []string{"isPending", "isNetworkBot", "cannotMessage", "isSelf"} {
		t.Run(flag, func(t *testing.T) {
			f := newFakeBeeper(t)
			chat := previewChat()
			f.addChat(chat)
			imp, st := newHandlerTestImporter(t, f)
			source := newBeeperTestSource(t, st, chat.AccountID)
			ctx := t.Context()
			first, err := imp.client.GetChat(ctx, chat.ID)
			require.NoError(t, err)
			chat.Participants[1][flag] = true
			opts := ImportOptions{AccountID: "signal", rosterState: &rosterWork{}, routeAccount: &Account{AccountID: "signal", Bridge: &AccountBridge{Type: "signal"}, Status: "connected"}}
			_, _, _, err = imp.ensureConversation(ctx, 0, source, first, opts, &ImportSummary{})
			require.NoError(t, err)
			assert.False(t, opts.rosterState.Verified)
			delete(chat.Participants[1], flag)
			missing, err := imp.client.GetChat(ctx, chat.ID)
			require.NoError(t, err)
			assert.NotEqual(t, rosterSignature(first, "signal"), rosterSignature(missing, "signal"))
		})
	}
}

func TestBeeperPreviewRefreshProof(t *testing.T) {
	f := newFakeBeeper(t)
	chat := previewChat()
	f.addChat(chat)
	imp, st := newHandlerTestImporter(t, f)
	source := newBeeperTestSource(t, st, chat.AccountID)
	ctx := t.Context()
	detail, err := imp.client.GetChat(ctx, chat.ID)
	require.NoError(t, err)
	_, err = st.EnsureConversationWithType(source, chat.ID, "direct_chat", "Fixture")
	require.NoError(t, err)
	opts := ImportOptions{AccountID: "signal", rosterState: &rosterWork{}, routeAccount: &Account{AccountID: "signal", Bridge: &AccountBridge{Type: "signal"}, Status: "connected"}}
	refresh := func(want bool) {
		id, complete, _, err := imp.ensureConversation(ctx, 0, source, detail, opts, &ImportSummary{})
		require.NoError(t, err)
		require.True(t, complete)
		var raw string
		require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT metadata FROM conversations WHERE id=?"), id).Scan(&raw))
		var metadata struct {
			Route store.MessagingRouteEvidence `json:"messaging_route"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &metadata))
		assert.Equal(t, want, metadata.Route.BeeperPeer != nil)
		assert.NotContains(t, raw, "+12025550123")
	}
	require.NoError(t, st.SetConversationPolicyOverride(ctx, source, chat.ID, conversationpolicy.Cold))
	refresh(false)
	require.NoError(t, st.SetConversationPolicyOverride(ctx, source, chat.ID, conversationpolicy.Full))
	refresh(true)
	opts.routeAccount.Status = "connecting"
	refresh(false)
	opts.routeAccount.Status = "connected"
	refresh(true)
}
