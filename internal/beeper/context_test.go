package beeper

import (
	"context"
	"encoding/json/v2"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
)

type contextFixture struct {
	imp        *Importer
	chat       *fakeChat
	source, id int64
	requests   []string
	account    string
}

func newContextFixture(t *testing.T) *contextFixture {
	t.Helper()
	return seedContext(t, false)
}

func seedContext(t *testing.T, secondChat bool) *contextFixture {
	t.Helper()
	f := newFakeBeeper(t)
	chat := budgetTestChat("room", 2, time.Now().UTC().Truncate(time.Second).Add(-time.Hour))
	f.addChat(chat)
	if secondChat {
		f.addChat(budgetTestChat("other", 1, chat.LastActivity))
	}
	imp, s := newHandlerTestImporter(t, f)
	_, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal", NoMedia: true})
	require.NoError(t, err)
	source := beeperSourceID(t, s)
	rows, err := s.StoredMessagesContext(t.Context(), source, rawArchiveFormat, []string{"room-1"})
	require.NoError(t, err)
	x := &contextFixture{imp: imp, chat: chat, source: source, id: rows["room-1"].ID, account: "signal"}
	require.Positive(t, x.id)
	x.installTransport(t, f)
	return x
}

func (x *contextFixture) installTransport(t *testing.T, f *fakeBeeper) {
	t.Helper()
	x.imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		x.requests = append(x.requests, r.URL.RequestURI())
		if r.URL.Path == "/v1/accounts/signal" {
			writeJSON(t, w, Account{AccountID: x.account, Status: "connected", Bridge: &AccountBridge{Type: "signal"}})
			return
		}
		f.handler()(w, r)
	})
}

func (x *contextFixture) refresh(ctx context.Context) (*ContextReport, error) {
	return x.imp.RefreshContext(ctx, x.id, func(account string) bool { return account == "signal" })
}

func (x *contextFixture) appendMessage(id, parent string) {
	m := x.chat.Msgs[len(x.chat.Msgs)-1]
	m.ID, m.Text, m.LinkedMessageID, m.Type = id, id, parent, "TEXT"
	m.SortKey++
	m.Timestamp = m.Timestamp.Add(time.Minute)
	x.chat.Msgs = append(x.chat.Msgs, m)
}

func (x *contextFixture) prependParent(id string) {
	parent := x.chat.Msgs[0]
	parent.ID, parent.Text = id, "earlier parent"
	parent.SortKey--
	parent.Timestamp = parent.Timestamp.Add(-time.Minute)
	x.chat.Msgs = append([]fakeMsg{parent}, x.chat.Msgs...)
}

func TestBeeperContextRefresh(t *testing.T) {
	x := newContextFixture(t)
	ctx := t.Context()
	x.chat.Msgs[1].Text = "updated\ntext"
	x.appendMessage("later", "")
	x.appendMessage("reply", "room-1")
	x.appendMessage("orphan", "unknown")
	x.appendMessage("reaction", "room-1")
	x.chat.Msgs[5].Type = "REACTION"
	r, err := x.refresh(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"/v1/accounts/signal", "/v1/chats/room?maxParticipantCount=-1", "/v1/chats/room/messages/room-1",
		"/v1/chats/room/messages?cursor=1&direction=before",
		"/v1/chats/room/messages?cursor=1&direction=after",
		"/v1/chats/room/messages?cursor=0&direction=after",
		"/v1/chats/room/messages?cursor=2&direction=before",
	}, x.requests)
	assert.True(t, r.AnchorChanged)
	assert.NotZero(t, r.CheckedAt)
	assert.NotEmpty(t, r.AfterGap)
	require.Len(t, r.Messages, 5)
	assert.Equal(t, "before", r.Messages[0].Position)
	assert.Equal(t, "anchor", r.Messages[1].Position)
	assert.Equal(t, "updated text", r.Messages[1].Snippet)
	assert.Equal(t, "after", r.Messages[2].Position)
	assert.False(t, r.Messages[2].RepliesToAnchor)
	assert.True(t, r.Messages[3].RepliesToAnchor)
	assert.True(t, r.Messages[4].MissingParent)

	x.requests = nil
	body, _, err := x.imp.store.GetMessageBodyAndRawContext(ctx, x.id)
	require.NoError(t, err)
	assert.Equal(t, "updated\ntext", body)
	rows, err := x.imp.store.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"reply", "orphan"})
	require.NoError(t, err)
	assert.Equal(t, x.id, rows["reply"].ReplyToMessageID.Int64)
	assert.False(t, rows["orphan"].ReplyToMessageID.Valid)
	assert.Empty(t, x.requests)
	x.prependParent("unknown")
	r, err = x.refresh(ctx)
	require.NoError(t, err)
	assert.False(t, r.AnchorChanged)
	require.Len(t, r.Messages, 6)
	assert.False(t, r.Messages[5].MissingParent)
	rows, err = x.imp.store.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"orphan"})
	require.NoError(t, err)
	assert.Equal(t, r.Messages[0].ID, rows["orphan"].ReplyToMessageID.Int64)
	x.chat.Msgs[5].LinkedMessageID = ""
	_, err = x.refresh(ctx)
	require.NoError(t, err)
	rows, err = x.imp.store.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"orphan"})
	require.NoError(t, err)
	assert.False(t, rows["orphan"].ReplyToMessageID.Valid)
}

func TestBeeperContextSingletonAndDeletion(t *testing.T) {
	x := newContextFixture(t)
	x.chat.Msgs = x.chat.Msgs[1:]
	r, err := x.refresh(t.Context())
	require.NoError(t, err)
	require.Len(t, r.Messages, 1)
	assert.Equal(t, "/v1/chats/room/messages", x.requests[len(x.requests)-1])
	x.chat.Msgs[0].IsDeleted = true
	r, err = x.refresh(t.Context())
	require.NoError(t, err)
	assert.True(t, r.AnchorChanged)
	assert.True(t, r.Messages[0].Deleted)
	assert.Empty(t, r.Messages[0].Snippet)
	_, _, err = x.imp.store.MessageArchiveChatContext(t.Context(), x.id)
	require.Error(t, err)
}

func TestBeeperContextRejectsBeforeWriting(t *testing.T) {
	for name, change := range map[string]func(*contextFixture){
		"account":            func(x *contextFixture) { x.account = "foreign" },
		"merged":             func(x *contextFixture) { x.chat.MergedIntoChatID = "other" },
		"missing":            func(x *contextFixture) { x.chat.Msgs = x.chat.Msgs[:1] },
		"sender":             func(x *contextFixture) { x.chat.Msgs[1].SenderID = "foreign" },
		"reassigned":         func(x *contextFixture) { x.chat.Msgs[1].Timestamp = x.chat.Msgs[1].Timestamp.Add(time.Second) },
		"wrong chat":         func(x *contextFixture) { x.chat.Msgs[0].ChatID = "other" },
		"wrong account":      func(x *contextFixture) { x.chat.Msgs[0].AccountID = "foreign" },
		"ignored cursor":     func(x *contextFixture) { x.chat.StuckHead = true },
		"other conversation": func(x *contextFixture) { x.appendMessage("other-0", "") },
		"foreign parent":     func(x *contextFixture) { x.appendMessage("reply", "other-0") },
		"duplicate":          func(x *contextFixture) { x.appendMessage("room-0", "") },
	} {
		t.Run(name, func(t *testing.T) {
			x := seedContext(t, name == "other conversation" || name == "foreign parent")
			x.chat.Msgs[1].Text = "must not persist"
			change(x)
			r, err := x.refresh(t.Context())
			require.Error(t, err)
			assert.Nil(t, r)
			assert.NotContains(t, err.Error(), "foreign")
			body, _, err := x.imp.store.GetMessageBodyAndRawContext(t.Context(), x.id)
			require.NoError(t, err)
			assert.Equal(t, "msg 1", body)
		})
	}
}

func TestBeeperContextBusyExcludedAndCancelled(t *testing.T) {
	x := newContextFixture(t)
	ctx := t.Context()
	_, err := x.imp.RefreshContext(ctx, x.id, func(string) bool { return false })
	require.Error(t, err)
	lock, err := x.imp.store.AcquireSyncExecutionContext(ctx, x.source)
	require.NoError(t, err)
	_, err = x.refresh(ctx)
	require.Error(t, err)
	require.NoError(t, lock.Release())
	assert.Empty(t, x.requests)
	marker := store.BeeperReanchorMarkerKey(x.source)
	require.NoError(t, x.imp.store.SetArchiveMarker(ctx, marker, "reassigned"))
	_, err = x.refresh(ctx)
	require.Error(t, err)
	assert.Empty(t, x.requests)
	require.NoError(t, x.imp.store.DeleteArchiveMarker(ctx, marker))
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	transport, ok := x.imp.client.http.Transport.(handlerTransport)
	require.True(t, ok)
	x.imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		transport(w, r)
		cancel()
	})
	_, err = x.refresh(cancelled)
	require.ErrorIs(t, err, context.Canceled)
	x.imp.client.http.Transport = transport
	_, err = x.refresh(ctx)
	require.NoError(t, err)
}

func TestBeeperContextRetryAfterRevert(t *testing.T) {
	for _, mode := range []string{"refresh", "sync"} {
		t.Run(mode, func(t *testing.T) {
			x := newContextFixture(t)
			s := x.imp.store
			ctx := t.Context()
			x.chat.Msgs[1].Text = "interrupted edit"
			release := failWrites(t, s, "message_bodies", "UPDATE")
			_, err := x.refresh(ctx)
			require.ErrorIs(t, err, errContextPartial)
			release()
			rows, err := s.StoredMessagesContext(ctx, x.source, pendingContextFormat, []string{"room-1"})
			require.NoError(t, err)
			assert.NotEmpty(t, rows["room-1"].Raw)
			assert.Equal(t, "interrupted edit", rows["room-1"].Snippet.String)
			x.chat.Msgs[1].Text = "msg 1"
			if mode == "sync" {
				_, err = x.imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true})
			} else {
				_, err = x.refresh(ctx)
			}
			require.NoError(t, err)
			rows, err = s.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"room-1"})
			require.NoError(t, err)
			assert.NotEmpty(t, rows["room-1"].Raw)
			assert.Equal(t, "msg 1", rows["room-1"].Snippet.String)
		})
	}
}

func TestBeeperContextInterruptedNeighbor(t *testing.T) {
	x := newContextFixture(t)
	ctx := t.Context()
	x.appendMessage("reply", "room-1")
	x.chat.Msgs[1].IsDeleted = true
	release := failWrites(t, x.imp.store, "message_bodies", "INSERT")
	_, err := x.refresh(ctx)
	require.ErrorIs(t, err, errContextPartial)
	release()
	_, _, err = x.imp.store.MessageArchiveChatContext(ctx, x.id)
	require.NoError(t, err)
	sender := x.chat.Msgs[2].SenderID
	x.chat.Msgs[2].SenderID = "different"
	_, err = x.refresh(ctx)
	require.ErrorIs(t, err, errContextIdentity)
	x.chat.Msgs[2].SenderID = sender
	report, err := x.refresh(ctx)
	require.NoError(t, err)
	require.Len(t, report.Messages, 3)
	assert.True(t, report.Messages[1].Deleted)
	assert.True(t, report.Messages[2].RepliesToAnchor)
	rows, err := x.imp.store.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"room-1", "reply"})
	require.NoError(t, err)
	assert.True(t, rows["room-1"].DeletedFromSourceAt.Valid)
	assert.Equal(t, x.id, rows["reply"].ReplyToMessageID.Int64)
	body, err := x.imp.store.GetMessageBodyText(ctx, rows["reply"].ID)
	require.NoError(t, err)
	assert.Equal(t, "reply", body)
}

func TestBeeperContextKeepsProgress(t *testing.T) {
	x := newContextFixture(t)
	s := x.imp.store
	ctx := t.Context()
	source, err := s.GetSourceByIDContext(ctx, x.source)
	require.NoError(t, err)
	prev, err := s.GetLastSuccessfulSyncContext(ctx, x.source)
	require.NoError(t, err)
	x.appendMessage("skipped", "")
	x.appendMessage("boundary", "room-0")
	state := latestBeeperState(t, x.imp)
	cs := state.EnsureChat(x.chat.ID)
	cs.PendingReplies = [][2]string{{"boundary", "room-0"}}
	cs.Done, cs.Newest, cs.Oldest = false, "3", "0"
	cs.ReconcileAfter = x.chat.Msgs[3].Timestamp.Format(time.RFC3339Nano)
	blob, err := state.Marshal()
	require.NoError(t, err)
	run, err := s.StartSyncContext(ctx, x.source, "incremental")
	require.NoError(t, err)
	require.NoError(t, s.FailSyncWithCheckpointContext(ctx, run, "stopped", &store.Checkpoint{PageToken: blob}))
	cp, err := s.GetLatestCheckpointedSyncContext(ctx, x.source)
	require.NoError(t, err)
	x.chat.Msgs[0].Text = "older edit"
	r, err := x.refresh(ctx)
	require.NoError(t, err)
	require.Len(t, r.Messages, 3)
	assert.Equal(t, "older edit", r.Messages[0].Snippet)
	assert.Equal(t, "boundary", r.Messages[2].Snippet)
	assert.Contains(t, r.AfterGap, "reports more")
	assert.Contains(t, r.AfterGap, "keep-history")
	rows, err := s.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"skipped", "boundary"})
	require.NoError(t, err)
	assert.NotContains(t, rows, "skipped")
	assert.Contains(t, rows, "boundary")
	// The interrupted backfill will flush the original parent without
	// revisiting the child. Reject both removal and replacement up front.
	x.chat.Msgs[0].Text = "must not persist"
	for _, parent := range []string{"", "room-1"} {
		x.chat.Msgs[3].LinkedMessageID = parent
		_, err = x.refresh(ctx)
		require.ErrorContains(t, err, "Resume the account sync")
	}
	body, err := s.GetMessageBodyText(ctx, r.Messages[0].ID)
	require.NoError(t, err)
	assert.Equal(t, "older edit", body)
	x.chat.StuckHead = true
	_, err = x.refresh(ctx)
	require.ErrorIs(t, err, errContextWindow)
	got, err := s.GetSourceByIDContext(ctx, x.source)
	require.NoError(t, err)
	assert.Equal(t, source.SyncCursor, got.SyncCursor)
	last, err := s.GetLastSuccessfulSyncContext(ctx, x.source)
	require.NoError(t, err)
	assert.Equal(t, prev, last)
	interrupted, err := s.GetLatestCheckpointedSyncContext(ctx, x.source)
	require.NoError(t, err)
	assert.Equal(t, cp, interrupted)
	x.chat.StuckHead = false
	x.chat.Msgs[0].Text = "older edit"
	_, err = x.imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true})
	require.NoError(t, err)
	require.Empty(t, latestBeeperState(t, x.imp).EnsureChat(x.chat.ID).PendingReplies)
	_, err = x.refresh(ctx)
	require.NoError(t, err)
	rows, err = s.StoredMessagesContext(ctx, x.source, rawArchiveFormat, []string{"boundary"})
	require.NoError(t, err)
	assert.Equal(t, x.id, rows["boundary"].ReplyToMessageID.Int64)
}

func TestBeeperContextPageGaps(t *testing.T) {
	x := newContextFixture(t)
	for i := range 21 {
		x.appendMessage("later-"+strconv.Itoa(i), "")
	}
	x.chat.Msgs[22].LinkedMessageID = "room-1"
	// Only the original older page has hasMore=false. All reverse
	// probes retain the fake server's default true.
	base, ok := x.imp.client.http.Transport.(handlerTransport)
	require.True(t, ok)
	x.imp.client.http.Transport = handlerTransport(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "cursor=1&direction=before" {
			f := newFakeBeeper(t)
			writeJSON(t, w, map[string]any{"items": []map[string]any{f.messageJSON(x.chat, &x.chat.Msgs[0])}, "hasMore": false})
			return
		}
		base(w, r)
	})
	report, err := x.refresh(t.Context())
	require.NoError(t, err)
	assert.Contains(t, report.BeforeGap, "unknown")
	assert.Contains(t, report.AfterGap, "reports more")
	require.Len(t, report.Messages, 22)
	rows, err := x.imp.store.StoredMessagesContext(t.Context(), x.source, rawArchiveFormat, []string{"later-0", "later-19", "later-20"})
	require.NoError(t, err)
	require.Contains(t, rows, "later-0")
	require.Contains(t, rows, "later-19")
	assert.Equal(t, rows["later-0"].ID, report.Messages[2].ID)
	assert.Equal(t, rows["later-19"].ID, report.Messages[21].ID)
	assert.NotContains(t, rows, "later-20")
	for _, m := range report.Messages {
		assert.False(t, m.RepliesToAnchor)
	}
}

func TestBeeperContextSyncRepairsInterruptedReply(t *testing.T) {
	for _, parent := range []string{"earlier", ""} {
		t.Run("parent="+parent, func(t *testing.T) {
			x := newContextFixture(t)
			ctx := t.Context()
			s := x.imp.store
			x.chat.Msgs[1].LinkedMessageID = "room-0"
			initial, err := x.refresh(ctx)
			require.NoError(t, err)
			require.Len(t, initial.Messages, 2)

			// The account cursor already includes the child. A normal sync will
			// only see the edit during reconciliation.
			x.chat.Msgs[1].LinkedMessageID = parent
			if parent != "" {
				x.prependParent(parent)
			}
			release := failWritesWhen(t, s, "messages", "UPDATE", "NEW.source_message_id = 'room-1' AND NEW.reply_to_message_id IS DISTINCT FROM OLD.reply_to_message_id")
			_, err = x.refresh(ctx)
			require.ErrorIs(t, err, errContextPartial)
			release()
			ids := []string{"room-1", "earlier"}
			rows, err := s.StoredMessagesContext(ctx, x.source, rawArchiveFormat, ids)
			require.NoError(t, err)
			require.Equal(t, initial.Messages[0].ID, rows["room-1"].ReplyToMessageID.Int64)
			var saved Message
			require.NoError(t, json.Unmarshal(rows["room-1"].Raw, &saved))
			require.Equal(t, parent, saved.LinkedMessageID)

			_, err = x.imp.Import(ctx, ImportOptions{AccountID: "signal", NoMedia: true})
			require.NoError(t, err)
			rows, err = s.StoredMessagesContext(ctx, x.source, rawArchiveFormat, ids)
			require.NoError(t, err)
			link := rows["room-1"].ReplyToMessageID
			if parent == "" {
				assert.False(t, link.Valid)
			} else {
				require.Contains(t, rows, parent)
				assert.Equal(t, rows[parent].ID, link.Int64)
			}
		})
	}
}
