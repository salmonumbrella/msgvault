package api

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"golang.org/x/sync/semaphore"
)

const arrivalPath = "/api/v1/messages/changes?arrivals=true"

func TestArrivalCursorAndReply(t *testing.T) {
	srv, st := newChangesServer(t)
	// Stop all rate limiters before the database closes.
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	parent := seedChangedMessages(t, st, 1)[0]
	source, err := st.GetOrCreateSource("gmail", "changes@example.com")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "changes-conv", "Thread")
	require.NoError(t, err)
	path := fmt.Sprintf("%s&reply_to_message_id=%d&conversation_id=%d&limit=1", arrivalPath, parent, conv)
	start := getChangesPage(t, srv, path+"&start=now&wait_seconds=20")
	require.Empty(t, start.Messages)
	seedMoreChangedMessages(t, st, "unrelated", 3)
	reply := func(id string) int64 {
		msg, err := st.UpsertMessageContext(t.Context(), &store.Message{
			SourceID: source.ID, ConversationID: conv, SourceMessageID: id, MessageType: "email",
			ReplyToMessageID: sql.NullInt64{Int64: parent, Valid: true},
		})
		require.NoError(t, err)
		return msg
	}
	deleted := reply("deleted")
	_, err = st.DB().ExecContext(t.Context(), st.Rebind("UPDATE messages SET deleted_at=CURRENT_TIMESTAMP WHERE id=?"), deleted)
	require.NoError(t, err)
	first, second := reply("first"), reply("second")
	srv.changesScanBudget = 2
	page := getChangesPage(t, srv, path+"&wait_seconds=1&cursor="+start.NextCursor)
	assert.Equal(t, []int64{first}, changedIDs(page))
	assert.True(t, page.HasMore)
	next := getChangesPage(t, srv, path+"&cursor="+page.NextCursor)
	assert.Equal(t, []int64{second}, changedIDs(next))
	assert.Empty(t, getChangesPage(t, srv, path+"&cursor="+next.NextCursor).Messages)
}

func TestArrivalWaitReleasesReaders(t *testing.T) {
	testutil.SkipIfPostgres(t, "virtual time exercises the SQLite wait loop")
	synctest.Test(t, func(t *testing.T) {
		srv, st := newChangesServer(t)
		// Stop all rate limiters before the database closes.
		t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
		src, _, err := testutil.CreateIndexedSourceMessage(t.Context(), st, "live@example.test", "existing", "original", "")
		require.NoError(t, err)
		_, err = st.StartSyncContext(t.Context(), src.ID, "full")
		require.NoError(t, err)
		srv.agentGrants = agentgrant.NewRegistry()
		issue := func() (string, string) {
			id, secret, _, err := srv.agentGrants.Issue("reader", []agentgrant.Permission{agentgrant.PermissionSearchRead}, []agentgrant.SourceRef{{ID: src.ID, Type: src.SourceType, Identifier: src.Identifier}}, time.Time{})
			require.NoError(t, err)
			return id, secret
		}
		get := func(ctx context.Context, secret, path string) *httptest.ResponseRecorder {
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
			req.Header.Set(apiprotocol.AgentTokenHeader, secret)
			w := httptest.NewRecorder()
			srv.Router().ServeHTTP(w, req)
			return w
		}
		id, revoked := issue()
		_, allowed := issue()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		wait := func(token string) <-chan *httptest.ResponseRecorder {
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- get(ctx, token, arrivalPath+"&wait_seconds=20&start=now") }()
			return done
		}
		denied, ok := wait(revoked), wait(allowed)
		synctest.Wait()
		require.Empty(t, denied)
		require.Empty(t, ok)
		assert.Empty(t, srv.readSnapshotSlots)
		assert.Zero(t, st.DB().Stats().InUse)
		assert.Equal(t, 200, get(ctx, allowed, "/api/v1/messages/changes?start=now").Code)
		require.True(t, srv.agentGrants.Revoke(id))
		_, message, err := testutil.CreateIndexedSourceMessage(ctx, st, src.Identifier, "new", "new message", "")
		require.NoError(t, err)
		synctest.Wait()
		require.Len(t, ok, 1)
		require.Len(t, denied, 1)
		assert.Equal(t, 401, (<-denied).Code)
		response := <-ok
		require.Equal(t, 200, response.Code, response.Body.String())
		var page ChangesResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
		assert.Equal(t, []int64{message}, changedIDs(page))
		timed := getChangesPage(t, srv, arrivalPath+"&wait_seconds=1&start=now")
		assert.Empty(t, timed.Messages)
		assert.NotEmpty(t, timed.NextCursor)
		ids := seedMoreChangedMessages(t, st, "later", 1)
		resumed := getChangesPage(t, srv, arrivalPath+"&cursor="+timed.NextCursor)
		assert.Equal(t, ids, changedIDs(resumed))
		pending := wait(allowed)
		synctest.Wait()
		cancel()
		synctest.Wait()
		require.Len(t, pending, 1)
	})
}

func TestArrivalLateReplyResume(t *testing.T) {
	testutil.SkipIfPostgres(t, "virtual time exercises the SQLite wait loop")
	synctest.Test(t, func(t *testing.T) {
		srv, st := newChangesServer(t)
		t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
		ctx := t.Context()
		source, err := st.GetOrCreateSource("slack", "late-fixture")
		require.NoError(t, err)
		conv, err := st.EnsureConversation(ctx, source.ID, "late-thread", "Thread")
		require.NoError(t, err)
		add := func(id string, parent int64) int64 {
			msg := &store.Message{SourceID: source.ID, ConversationID: conv, SourceMessageID: id, MessageType: "slack"}
			if parent != 0 {
				msg.ReplyToMessageID = sql.NullInt64{Int64: parent, Valid: true}
			}
			mid, err := st.UpsertMessageContext(ctx, msg)
			require.NoError(t, err)
			return mid
		}
		parent := add("parent", 0)
		add("old", 0)
		path := fmt.Sprintf("%s&reply_to_message_id=%d", arrivalPath, parent)
		start := getChangesPage(t, srv, path+"&start=now")
		normal := getChangesPage(t, srv, arrivalPath+"&start=now")
		child := add("child", 0)
		pending := getChangesPage(t, srv, path+"&cursor="+start.NextCursor)
		require.Empty(t, pending.Messages)
		ordinary := getChangesPage(t, srv, arrivalPath+"&cursor="+normal.NextCursor)
		require.Equal(t, []int64{child}, changedIDs(ordinary))
		require.NoError(t, st.SetReplyToContext(ctx, source.ID, "old", "parent"))
		require.NoError(t, st.SetReplyToContext(ctx, source.ID, "child", "parent"))
		linked := getChangesPage(t, srv, path+"&cursor="+pending.NextCursor)
		assert.Equal(t, []int64{child}, changedIDs(linked))
		assert.Empty(t, getChangesPage(t, srv, path+"&cursor="+linked.NextCursor).Messages)
		assert.Empty(t, getChangesPage(t, srv, arrivalPath+"&cursor="+ordinary.NextCursor).Messages)
		already := add("already", parent)
		alreadyPage := getChangesPage(t, srv, path+"&cursor="+linked.NextCursor)
		assert.Equal(t, []int64{already}, changedIDs(alreadyPage))
		require.NoError(t, st.SetReplyToContext(ctx, source.ID, "already", "missing"))
		require.NoError(t, st.SetReplyToContext(ctx, source.ID, "already", "parent"))
		assert.Empty(t, getChangesPage(t, srv, path+"&cursor="+alreadyPage.NextCursor).Messages)

		_, err = st.StartSyncContext(ctx, source.ID, "full")
		require.NoError(t, err)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- doGet(ctx, srv, path+"&start=now&wait_seconds=20") }()
		synctest.Wait()
		wakeChild := add("wake-child", 0)
		synctest.Wait()
		require.Empty(t, done)
		require.NoError(t, st.SetMessageReplyContext(ctx, wakeChild, parent))
		synctest.Wait()
		require.Len(t, done, 1)
		response := <-done
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var page ChangesResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
		assert.Equal(t, []int64{wakeChild}, changedIDs(page))
	})
}

func TestArrivalSenderAppearsAfterStart(t *testing.T) {
	srv, st := newChangesServer(t)
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	src, err := st.GetOrCreateSource("gmail", "synthetic@example.test")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(t.Context(), src.ID, "thread", "Thread")
	require.NoError(t, err)
	path := fmt.Sprintf("%s&sender=alice%%40example.test&source_id=%d", arrivalPath, src.ID)
	start := getChangesPage(t, srv, path+"&start=now")
	alice, err := st.EnsureParticipant("alice@example.test", "Alice", "example.test")
	require.NoError(t, err)
	bob, err := st.EnsureParticipant("bob@example.test", "Bob", "example.test")
	require.NoError(t, err)
	add := func(id string, sender int64) int64 {
		msg, err := st.UpsertMessageContext(t.Context(), &store.Message{SourceID: src.ID, ConversationID: conv, SourceMessageID: id, MessageType: "email", SenderID: sql.NullInt64{Int64: sender, Valid: true}})
		require.NoError(t, err)
		return msg
	}
	add("other", bob)
	wanted := add("wanted", alice)
	page := getChangesPage(t, srv, path+"&cursor="+start.NextCursor)
	assert.Equal(t, []int64{wanted}, changedIDs(page))
	assert.Equal(t, http.StatusBadRequest, doGet(t.Context(), srv, fmt.Sprintf("%s&sender=bob%%40example.test&source_id=%d&cursor=%s", arrivalPath, src.ID, start.NextCursor)).Code)
}

func TestArrivalReplyAvailabilityScoped(t *testing.T) {
	srv, st := newChangesServer(t)
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	parent := seedChangedMessages(t, st, 1)[0]
	offline, err := st.GetOrCreateSource("gmail", "changes@example.com")
	require.NoError(t, err)
	live, err := st.GetOrCreateSource("test", "live@example.test")
	require.NoError(t, err)
	_, err = st.StartSyncContext(t.Context(), live.ID, "full")
	require.NoError(t, err)
	page := getChangesPage(t, srv, fmt.Sprintf("%s&reply_to_message_id=%d&start=now&wait_seconds=1", arrivalPath, parent))
	assert.True(t, page.NotLive)
	assert.Equal(t, []int64{offline.ID}, page.NotLiveSourceIDs)
}

func TestArrivalSourceAvailability(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	soon := now.Add(30 * time.Second).Format(time.RFC3339)
	later := now.Add(time.Hour).Format(time.RFC3339)
	for _, tc := range []struct {
		name       string
		status     SourceStatus
		live, slow bool
	}{
		{"offline", SourceStatus{}, false, true},
		{"soon", SourceStatus{Scheduled: true, NextSyncAt: &soon}, true, false},
		{"slow", SourceStatus{Scheduled: true, NextSyncAt: &later}, true, true},
		{"queued", SourceStatus{SchedulerQueued: true}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live, slow := arrivalSourceAvailability(tc.status, now)
			assert.Equal(t, tc.live, live)
			assert.Equal(t, tc.slow, slow)
		})
	}
}

func TestArrivalCursorStrictAndOrdinaryResponse(t *testing.T) {
	srv, _ := newChangesServer(t)
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	page := getChangesPage(t, srv, arrivalPath+"&start=now")
	encoded := strings.TrimPrefix(page.NextCursor, "arrivals.1.")
	data, err := base64.RawURLEncoding.DecodeString(encoded)
	require.NoError(t, err)
	var payload map[string]any
	require.NoError(t, json.Unmarshal(data, &payload))
	payload["future"] = true
	data, err = json.Marshal(payload)
	require.NoError(t, err)
	unknown := "arrivals.1." + base64.RawURLEncoding.EncodeToString(data)
	delete(payload, "future")
	payload["i"] = 999999
	data, err = json.Marshal(payload)
	require.NoError(t, err)
	ordinary := getChangesPage(t, srv, "/api/v1/messages/changes?start=now")
	filteredPath := arrivalPath + "&reply_to_message_id=1&sender=alice%40example.test"
	filtered := getChangesPage(t, srv, filteredPath+"&start=now")
	for _, tc := range []struct{ name, path, code string }{
		{"unknown field", arrivalPath + "&cursor=" + unknown, "invalid_cursor"},
		{"version", arrivalPath + "&cursor=" + strings.Replace(page.NextCursor, "arrivals.1.", "arrivals.2.", 1), "invalid_cursor"},
		{"position", arrivalPath + "&cursor=arrivals.1." + base64.RawURLEncoding.EncodeToString(data), "invalid_cursor"},
		{"arrival on ordinary feed", "/api/v1/messages/changes?cursor=" + page.NextCursor, "invalid_cursor"},
		{"ordinary on arrival feed", arrivalPath + "&cursor=" + ordinary.NextCursor, "invalid_cursor"},
		{"reply mismatch", arrivalPath + "&reply_to_message_id=2&sender=alice%40example.test&cursor=" + filtered.NextCursor, "invalid_cursor"},
		{"sender mismatch", arrivalPath + "&reply_to_message_id=1&sender=bob%40example.test&cursor=" + filtered.NextCursor, "invalid_cursor"},
		{"reply zero", arrivalPath + "&reply_to_message_id=0", "invalid_reply_to_message_id"},
		{"duplicate arrivals", arrivalPath + "&arrivals=false", "invalid_arrivals"},
		{"empty arrivals", "/api/v1/messages/changes?arrivals=", "invalid_arrivals"},
		{"wait zero", arrivalPath + "&wait_seconds=0", "invalid_wait_seconds"},
		{"wait high", arrivalPath + "&wait_seconds=21", "invalid_wait_seconds"},
		{"wait malformed", arrivalPath + "&wait_seconds=bad", "invalid_wait_seconds"},
		{"wait ordinary", "/api/v1/messages/changes?wait_seconds=1", "invalid_wait_seconds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := doGet(t.Context(), srv, tc.path)
			assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
			assert.Equal(t, tc.code, decodeErrorEnvelope(t, w).Error)
		})
	}
}

func TestArrivalWaitSlotTimeoutResumes(t *testing.T) {
	testutil.SkipIfPostgres(t, "virtual time exercises the SQLite wait loop")
	synctest.Test(t, func(t *testing.T) {
		srv, st := newChangesServer(t)
		t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
		srv.changesSlots = semaphore.NewWeighted(1)
		srv.routeSlotWait = time.Second
		src, _, err := testutil.CreateIndexedSourceMessage(t.Context(), st, "live@example.test", "existing", "original", "")
		require.NoError(t, err)
		_, err = st.StartSyncContext(t.Context(), src.ID, "full")
		require.NoError(t, err)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- doGet(t.Context(), srv, arrivalPath+"&start=now&wait_seconds=20") }()
		synctest.Wait()
		require.NoError(t, srv.changesSlots.Acquire(t.Context(), 1))
		_, message, err := testutil.CreateIndexedSourceMessage(t.Context(), st, src.Identifier, "new", "new", "")
		require.NoError(t, err)
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		require.Len(t, done, 1)
		response := <-done
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var page ChangesResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &page))
		assert.Empty(t, page.Messages)
		require.NotEmpty(t, page.NextCursor)
		srv.changesSlots.Release(1)
		resumed := getChangesPage(t, srv, arrivalPath+"&cursor="+page.NextCursor)
		assert.Equal(t, []int64{message}, changedIDs(resumed))
	})
}
