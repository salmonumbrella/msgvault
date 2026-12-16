package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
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
	assert.True(t, start.NotLive)
	assert.Equal(t, []int64{source.ID}, start.NotLiveSourceIDs)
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
	ordinary := getChangesPage(t, srv, "/api/v1/messages/changes?start=now")
	for _, target := range []string{
		"/api/v1/messages/changes?cursor=" + start.NextCursor,
		arrivalPath + "&cursor=" + ordinary.NextCursor,
		arrivalPath + "&cursor=" + start.NextCursor,
		arrivalPath + "&reply_to_message_id=0",
		arrivalPath + "&arrivals=false", "/api/v1/messages/changes?arrivals=",
		arrivalPath + "&wait_seconds=0", arrivalPath + "&wait_seconds=21", arrivalPath + "&wait_seconds=bad",
		"/api/v1/messages/changes?wait_seconds=1",
	} {
		w := doGet(t.Context(), srv, target)
		assert.Equal(t, 400, w.Code, target)
	}
}

func TestArrivalWaitReleasesReaders(t *testing.T) {
	testutil.SkipIfPostgres(t, "virtual time exercises the SQLite wait loop")
	synctest.Test(t, func(t *testing.T) {
		srv, st := newChangesServer(t)
		// Stop all rate limiters before the database closes.
		t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
		src, _, err := testutil.CreateIndexedSourceMessage(t.Context(), st, "live@example.test", "existing", "original", "")
		require.NoError(t, err)
		offline, err := st.GetOrCreateSource("test", "offline@example.test")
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
		assert.Equal(t, 403, get(ctx, allowed, fmt.Sprintf("%s&source_id=%d", arrivalPath, offline.ID)).Code)
		require.True(t, srv.agentGrants.Revoke(id))
		_, _, err = testutil.CreateIndexedSourceMessage(ctx, st, src.Identifier, "existing", "edited", "")
		require.NoError(t, err)
		synctest.Wait()
		require.Empty(t, ok)
		require.Empty(t, denied)
		_, message, err := testutil.CreateIndexedSourceMessage(ctx, st, src.Identifier, "new", "Your verification code is 482913", "")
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
		assert.NotContains(t, response.Body.String(), "482913")
		assert.Empty(t, page.NotLiveSourceIDs)
		timed := getChangesPage(t, srv, arrivalPath+"&wait_seconds=1&start=now")
		assert.Empty(t, timed.Messages)
		assert.False(t, timed.NotLive)
		assert.Equal(t, []int64{offline.ID}, timed.NotLiveSourceIDs)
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
