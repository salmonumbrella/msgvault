package store_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestProviderConversationState(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("beeper", "one")
	require.NoError(t, err)
	id, err := st.EnsureConversation(ctx, src.ID, "chat", "Chat")
	require.NoError(t, err)
	at := time.Date(2026, 1, 1, 1, 0, 0, 0, time.UTC)
	report := store.ProviderConversationObservation{SourceConversationID: "chat", IsArchived: new(false), IsLowPriority: new(true), UnreadCount: new(int64(0)), MarkedUnread: new(true), IsPinned: new(false), IsMuted: new(true), UnreadMentionsCount: new(int64(2))}
	save := func(when time.Time, o ...store.ProviderConversationObservation) {
		t.Helper()
		err := st.ObserveProviderConversationsContext(ctx, src.ID, when, o, nil)
		require.NoError(t, err)
	}
	check := func(inbox, read string) {
		t.Helper()
		var gotInbox, gotRead string
		var count, mentions *int64
		var muted, low, pinned *bool
		require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT "+store.ConversationStateSQL+" FROM provider_conversation_observations obs").Scan(&gotInbox, &gotRead, &count, &mentions, &muted, &low, &pinned))
		assert.Equal(t, inbox, gotInbox)
		assert.Equal(t, read, gotRead)
		assert.Equal(t, report.UnreadCount, count)
		assert.Equal(t, report.UnreadMentionsCount, mentions)
		assert.Equal(t, report.IsMuted, muted)
		assert.Equal(t, report.IsLowPriority, low)
		assert.Equal(t, report.IsPinned, pinned)
	}
	save(at, report, store.ProviderConversationObservation{SourceConversationID: "absent"})
	save(at.Add(time.Hour), report)
	check("inbox", "unread")
	var stamp time.Time
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT changed_at FROM provider_conversation_observations").Scan(&stamp))
	assert.True(t, at.Equal(stamp))
	if !st.IsPostgreSQL() {
		var count int
		require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM cache_related_change_journal WHERE dataset='conversation_state' AND message_id=0").Scan(&count))
		assert.Equal(t, 1, count)
	}
	older := at.Add(-time.Second)
	save(older, store.ProviderConversationObservation{SourceConversationID: "chat"})
	err = st.ObserveProviderConversationsContext(ctx, src.ID, older, nil, []string{"chat"})
	require.NoError(t, err)
	check("inbox", "unread")
	report.IsArchived = new(true)
	report.MarkedUnread = nil
	save(at.Add(time.Second), report)
	check("outside", "read")
	report = store.ProviderConversationObservation{SourceConversationID: "chat"}
	save(at.Add(2*time.Second), report)
	check("unknown", "unknown")
	report.UnreadCount = new(int64(1))
	save(at.Add(time.Hour), report)
	check("unknown", "unread")
	_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM conversations WHERE id=?"), id)
	require.NoError(t, err)
	var n int
	require.NoError(t, st.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM provider_conversation_observations").Scan(&n))
	assert.Zero(t, n)
}

func TestProviderConversationStateAtomicAndScoped(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	src, err := st.GetOrCreateSource("beeper", "one")
	require.NoError(t, err)
	for _, name := range []string{"first", "second"} {
		_, err = st.EnsureConversation(ctx, src.ID, name, name)
		require.NoError(t, err)
	}
	// Reject the second insert after the first has succeeded.
	fail := `CREATE TRIGGER fail_state BEFORE INSERT ON provider_conversation_observations
 WHEN NEW.unread_count=2 BEGIN SELECT RAISE(ABORT,'fixture'); END`
	if st.IsPostgreSQL() {
		fail = "ALTER TABLE provider_conversation_observations ADD CONSTRAINT fixture_failure CHECK (unread_count <> 2)"
	}
	_, err = st.DB().ExecContext(ctx, fail)
	require.NoError(t, err)
	seen := []store.ProviderConversationObservation{{SourceConversationID: "first", UnreadCount: new(int64(1))}, {SourceConversationID: "second", UnreadCount: new(int64(2))}}
	err = st.ObserveProviderConversationsContext(ctx, src.ID, time.Now(), seen, nil)
	require.ErrorContains(t, err, "fixture")
	ids, err := st.SourceConversationObservationsContext(ctx, src.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"first": false, "second": false}, ids)
	run, err := st.StartSyncContext(ctx, src.ID, "incremental")
	require.NoError(t, err)
	scoped := st.ScopedToSync(src.ID, run)
	other, err := st.GetOrCreateSource("beeper", "two")
	require.NoError(t, err)
	_, err = st.EnsureConversation(ctx, other.ID, "first", "first")
	require.NoError(t, err)
	err = scoped.ObserveProviderConversationsContext(ctx, other.ID, time.Now(), seen[:1], nil)
	require.ErrorContains(t, err, "scoped to source")
	ids, err = st.SourceConversationObservationsContext(ctx, other.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"first": false}, ids)
	err = st.ScopedToSync(src.ID, run+1).ObserveProviderConversationsContext(ctx, src.ID, time.Now(), seen[:1], nil)
	require.Error(t, err)
	err = scoped.ObserveProviderConversationsContext(ctx, src.ID, time.Now(), seen[:1], nil)
	require.NoError(t, err)
	ids, err = st.SourceConversationObservationsContext(ctx, other.ID)
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"first": false}, ids)
}

func TestProviderConversationStateSameChatInTwoSources(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	var sources []int64
	for _, name := range []string{"one", "two"} {
		src, err := st.GetOrCreateSource("beeper", name)
		require.NoError(t, err)
		sources = append(sources, src.ID)
		_, err = st.EnsureConversation(ctx, src.ID, "shared-chat", "Shared")
		require.NoError(t, err)
	}
	err := st.ObserveProviderConversationsContext(ctx, sources[0], time.Now(), []store.ProviderConversationObservation{{SourceConversationID: "shared-chat", MarkedUnread: new(true)}}, nil)
	require.NoError(t, err)
	ids, err := st.SourceConversationObservationsContext(ctx, sources[1])
	require.NoError(t, err)
	assert.Equal(t, map[string]bool{"shared-chat": false}, ids)
	for _, source := range sources[1:] {
		err := st.ObserveProviderConversationsContext(ctx, source, time.Now(), []store.ProviderConversationObservation{{SourceConversationID: "shared-chat", MarkedUnread: new(true)}}, nil)
		require.NoError(t, err)
	}
	for _, source := range sources {
		ids, err := st.SourceConversationObservationsContext(ctx, source)
		require.NoError(t, err)
		assert.Equal(t, map[string]bool{"shared-chat": true}, ids)
	}
}
