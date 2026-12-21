package beeper

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestRefreshConversationState(t *testing.T) {
	ctx := t.Context()
	f := newFakeBeeper(t)
	f.chatPageSize = 1
	container := &fakeChat{ID: "container", AccountID: "native", MemberAccountIDs: []string{"one", "two"}, Merge: &ChatMerge{ChatIDs: []string{"first", "second"}}, State: map[string]any{
		"isArchived": false, "isMarkedUnread": true, "unreadCount": 0, "isLowPriority": true, "isMuted": false, "isPinned": true, "unreadMentionsCount": 3, "reminder": nil}}
	f.addChat(container)
	f.addChat(&fakeChat{ID: "first", AccountID: "one", DetailOnly: true, MergedIntoChatID: "container", State: map[string]any{"isArchived": true, "unreadCount": 0, "reminder": map[string]any{}}})
	f.addChat(&fakeChat{ID: "second", AccountID: "two", DetailOnly: true, MergedIntoChatID: "container", State: map[string]any{"isArchived": false}})
	f.addChat(&fakeChat{ID: "other", AccountID: "two", State: map[string]any{"isArchived": true, "unreadCount": 2}})
	imp, st, closeServer := newTestImporter(t, f)
	t.Cleanup(closeServer)
	sources := map[string]int64{}
	for _, account := range []string{"one", "two", "excluded", "paused"} {
		src, err := st.GetOrCreateSource("beeper", account)
		require.NoError(t, err)
		sources[account] = src.ID
		for _, chat := range []string{"container", "first", "other"} {
			_, err = st.EnsureConversation(ctx, src.ID, chat, chat)
			require.NoError(t, err)
		}
	}
	require.NoError(t, st.SetArchiveMarker(ctx, store.BeeperReanchorMarkerKey(sources["paused"]), "fixture"))
	check := func(account, chat, inbox, read string) {
		t.Helper()
		var gotInbox, gotRead string
		err := st.DB().QueryRowContext(ctx, st.Rebind(`SELECT inbox_state,read_state FROM (SELECT `+store.ConversationStateSQL+`
 FROM conversations c LEFT JOIN provider_conversation_observations obs ON obs.conversation_id=c.id
 WHERE c.source_id=? AND c.source_conversation_id=?) state`), sources[account], chat).Scan(&gotInbox, &gotRead)
		require.NoError(t, err)
		assert.Equal(t, inbox, gotInbox)
		assert.Equal(t, read, gotRead)
	}
	accounts := []string{"one", "two"}
	changed, err := imp.RefreshConversationState(ctx, accounts, false)
	require.NoError(t, err)
	assert.True(t, changed)
	for _, account := range accounts {
		check(account, "container", "inbox", "unread")
		check(account, "first", "outside", "read")
		check(account, "other", "outside", "unread")
	}
	check("excluded", "container", "unknown", "unknown")
	check("paused", "container", "unknown", "unknown")
	requests := strings.Join(f.requests(), " ")
	assert.Equal(t, 1, strings.Count(requests, "/v1/chats/first?"))
	assert.NotContains(t, requests, "/v1/chats/second?")
	assert.NotContains(t, requests, "lastActivityAfter")
	assert.NotContains(t, requests, "accountIDs")
	assert.Contains(t, requests, "limit=200")
	var mentions int64
	var pinned, muted, low bool
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT unread_mentions_count,is_pinned,is_muted,is_low_priority FROM provider_conversation_observations WHERE is_pinned").Scan(&mentions, &pinned, &muted, &low))
	assert.Equal(t, int64(3), mentions)
	assert.True(t, pinned && low && !muted)
	changed, err = imp.RefreshConversationState(ctx, accounts, false)
	require.NoError(t, err)
	assert.False(t, changed)
	f.mu.Lock()
	container.State = map[string]any{"isArchived": true, "unreadCount": 0}
	f.mu.Unlock()
	f.resetRequests()
	changed, err = imp.RefreshConversationState(ctx, []string{"one"}, true)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Contains(t, f.requests()[0], "accountIDs=one")
	check("one", "container", "outside", "read")
	check("two", "container", "inbox", "unread")
	f.resetRequests()
	changed, err = imp.RefreshConversationState(ctx, accounts, true)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Contains(t, strings.Join(f.requests(), " "), "accountIDs=two")
	check("two", "container", "outside", "read")
}

func TestRefreshConversationStateMissing(t *testing.T) {
	ctx := t.Context()
	f := newFakeBeeper(t)
	imp, st, closeServer := newTestImporter(t, f)
	t.Cleanup(closeServer)
	src, err := st.GetOrCreateSource("beeper", "one")
	require.NoError(t, err)
	var seen []store.ProviderConversationObservation
	for _, id := range []string{"gone", "moved", "failure"} {
		_, err = st.EnsureConversation(ctx, src.ID, id, id)
		require.NoError(t, err)
		seen = append(seen, store.ProviderConversationObservation{SourceConversationID: id, IsArchived: new(true)})
	}
	_, err = st.ObserveProviderConversationsContext(ctx, src.ID, time.Now().Add(-time.Hour), seen, nil)
	require.NoError(t, err)
	f.addChat(&fakeChat{ID: "moved", DetailOnly: true, State: map[string]any{"isArchived": false}})
	f.setChatGetFailure("failure", true)
	changed, err := imp.RefreshConversationState(ctx, []string{"one"}, false)
	require.Error(t, err)
	assert.True(t, changed)
	ids, err := st.ProviderObservedConversationIDsContext(ctx, src.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"moved": true, "failure": true}, ids)
	var archived bool
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT is_archived FROM provider_conversation_observations obs JOIN conversations c ON c.id=obs.conversation_id WHERE c.source_conversation_id='moved'").Scan(&archived))
	assert.False(t, archived)
}

func TestRefreshConversationStatePartialListing(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("beeper", "one")
	require.NoError(t, err)
	for _, id := range []string{"quiet", "absent"} {
		_, err = st.EnsureConversation(ctx, src.ID, id, id)
		require.NoError(t, err)
	}
	_, err = st.ObserveProviderConversationsContext(ctx, src.ID, time.Now(), []store.ProviderConversationObservation{{SourceConversationID: "absent"}}, nil)
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("cursor") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		writeJSON(t, w, map[string]any{"items": []map[string]any{{"id": "quiet", "unreadCount": 4}}, "hasMore": true, "oldestCursor": "next"})
	}))
	t.Cleanup(srv.Close)
	imp := NewImporter(st, NewClient(srv.URL, testToken, 10000))
	changed, err := imp.RefreshConversationState(ctx, []string{"one"}, false)
	require.Error(t, err)
	assert.True(t, changed)
	ids, err := st.ProviderObservedConversationIDsContext(ctx, src.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"absent": true, "quiet": true}, ids)
}

func TestRefreshConversationStateShortListingRequiresNotFound(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("beeper", "one")
	require.NoError(t, err)
	_, err = st.EnsureConversation(ctx, src.ID, "retained", "retained")
	require.NoError(t, err)
	_, err = st.ObserveProviderConversationsContext(ctx, src.ID, time.Now(), []store.ProviderConversationObservation{{SourceConversationID: "retained", IsArchived: new(true)}}, nil)
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/chats/search" {
			writeJSON(t, w, map[string]any{"items": []any{}, "hasMore": true, "oldestCursor": ""})
			return
		}
		writeJSON(t, w, map[string]any{"id": "retained", "isArchived": true})
	}))
	t.Cleanup(srv.Close)
	imp := NewImporter(st, NewClient(srv.URL, testToken, 10000))
	_, err = imp.RefreshConversationState(ctx, []string{"one"}, false)
	require.NoError(t, err)
	ids, err := st.ProviderObservedConversationIDsContext(ctx, src.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"retained": true}, ids)
}
