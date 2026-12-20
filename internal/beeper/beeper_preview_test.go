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
	f := newFakeBeeper(t)
	chat := previewChat()
	f.addChat(chat)
	imp, st := newHandlerTestImporter(t, f)
	provider := f.handler()
	imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/accounts/signal" {
			_, _ = w.Write([]byte(`{"accountID":"signal","bridge":{"type":"signal"},"status":"connected"}`))
			return
		}
		provider(w, r)
	})
	ctx := t.Context()
	_, err := imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true})
	require.NoError(t, err)
	imp.client.http.Transport = handlerTransport(func(http.ResponseWriter, *http.Request) { assert.Fail(t, "unexpected provider call") })
	pid, err := st.EnsureParticipantByIdentifier("email", "synthetic@example.test", "Fixture")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipant(pid)
	require.NoError(t, err)
	add := func(personID int64) {
		_, err := st.AddPersonContactPointContext(ctx, personID, store.PersonContactPointInput{AddressKind: store.ContactAddressPhone, OriginalValue: "+1 202 555 0123", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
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
	check("propose_link")
	check("propose_link")
	after, err := st.GetPersonMessagingRoutesContext(ctx, store.PersonMessagingRouteQuery{PersonUID: person.VCardUID})
	require.NoError(t, err)
	assert.Equal(t, before.Routes, after.Routes)
	assert.Equal(t, before.ContactPoints, after.ContactPoints)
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
