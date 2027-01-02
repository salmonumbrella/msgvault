package chatwoot

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/loops"
	"go.kenn.io/msgvault/internal/rederive"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/chatwootapi"
)

func agentMessage(id, at int64, content string) map[string]any {
	m := chatwootapi.Message(id, at, map[string]any{"id": int64(8), "type": "user", "email": "owner@example.com"})
	m["message_type"], m["content"] = 1, content
	return m
}

func checkRequest(t *testing.T, st *store.Store, want string) {
	t.Helper()
	// Let reminders mature without advancing the sync clock past the delivery window.
	result, err := loops.List(t.Context(), st, loops.Options{}, now().Add(loops.AwaitingAfter))
	require.NoError(t, err)
	var kinds []string
	for _, loop := range result.Loops {
		kinds = append(kinds, loop.Kind)
	}
	if want == "" {
		assert.Empty(t, kinds)
	} else {
		assert.Equal(t, []string{want}, kinds)
	}
}

func TestUnsentMessagesDoNotSettleRequests(t *testing.T) {
	t.Parallel()
	at := now().Add(-5 * 24 * time.Hour).Unix()
	customer := chatwootapi.Message(101, at, map[string]any{"id": int64(7), "type": "contact", "phone_number": "+12025550101"})
	customer["content"] = "Can you confirm my refund?"
	note := agentMessage(102, at+1, "The refund is approved.")
	note["private"] = true
	question := agentMessage(101, at, "Can you send me the order number?")
	notice := chatwootapi.Message(102, at+1, nil)
	notice["message_type"], notice["content"] = 2, "Conversation was marked resolved by Example Agent"
	greeting := agentMessage(102, at+1, "Welcome!")
	greeting["message_type"] = 3
	survey := chatwootapi.Message(102, at+1, nil)
	survey["message_type"], survey["content"] = 3, "How was your experience?"
	failed := agentMessage(102, at, "Can you confirm delivery?")
	failed["status"] = "failed"
	for _, tc := range []struct {
		name     string
		messages []map[string]any
		want     string
	}{
		{"private_note", []map[string]any{customer, note}, loops.ReplyOwed},
		{"system_notice", []map[string]any{question, notice}, loops.AwaitingReply},
		{"greeting", []map[string]any{customer, greeting}, loops.ReplyOwed},
		{"survey", []map[string]any{question, survey}, loops.AwaitingReply},
		{"failed_send", []map[string]any{failed}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			imp, _ := contractRegister(t, st, newContractAPI(t, 20, tc.messages))
			_, err := imp.Import(ctx, ImportOptions{InboxID: 7, IncludePrivate: true, SelfAgentIDs: []int64{8}})
			require.NoError(t, err)
			checkRequest(t, st, tc.want)
			id := contractArchivedMessageID(t, st, "102")
			marks, err := st.LoadMessageMarks(ctx, []int64{id})
			require.NoError(t, err)
			require.Contains(t, marks, id)
			assert.False(t, marks[id].IsDraft)
			projector, err := activity.NewProjector(activityrepo.New(st), activity.Options{Timezone: "UTC", BatchSize: 10, MaxDirectCounterparts: 25})
			require.NoError(t, err)
			_, err = projector.RunOnce(ctx)
			require.NoError(t, err)
			var events int
			require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind("SELECT COUNT(*) FROM activity_events WHERE message_id = ?"), id).Scan(&events))
			assert.Zero(t, events)
		})
	}
}

func TestFailedSendCountsOnceDelivered(t *testing.T) {
	t.Parallel()
	at := now().Add(-5 * 24 * time.Hour).Unix()
	m := agentMessage(102, at, "Can you confirm delivery?")
	m["status"] = "failed"
	api := newContractAPI(t, 20, []map[string]any{m})
	api.ActivityAt[42] = at
	st := testutil.NewTestStore(t)
	imp, _ := contractRegister(t, st, api)
	opts := ImportOptions{InboxID: 7, SelfAgentIDs: []int64{8}}
	_, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	checkRequest(t, st, "")
	api.TakeRequests()

	api.Mu.Lock()
	m["status"] = "delivered"
	api.Mu.Unlock()
	_, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	checkRequest(t, st, loops.AwaitingReply)
	assert.Contains(t, api.TakeRequests(), "messages 42 102 103")
	_, syncErr := imp.Import(t.Context(), opts)
	require.NoError(t, syncErr)
	assert.NotContains(t, strings.Join(api.TakeRequests(), "\n"), "messages ")
}

func TestSentMessageStopsCountingOnceFailed(t *testing.T) {
	t.Parallel()
	at := now().Add(-time.Hour).Unix()
	m := agentMessage(102, at, "Can you confirm delivery?")
	api := newContractAPI(t, 20, []map[string]any{m})
	st := testutil.NewTestStore(t)
	imp, _ := contractRegister(t, st, api)
	opts := ImportOptions{InboxID: 7, SelfAgentIDs: []int64{8}}
	for i, status := range []string{"sent", "failed", "sent", "failed", "read"} {
		api.Mu.Lock()
		m["status"] = status
		api.Mu.Unlock()
		_, err := imp.Import(t.Context(), opts)
		require.NoError(t, err)
		if i > 0 {
			assert.Contains(t, api.TakeRequests(), "messages 42 102 103")
		} else {
			api.TakeRequests()
		}
		if status == "failed" {
			checkRequest(t, st, "")
		} else {
			checkRequest(t, st, loops.AwaitingReply)
		}
	}
	_, syncErr := imp.Import(t.Context(), opts)
	require.NoError(t, syncErr)
	assert.NotContains(t, strings.Join(api.TakeRequests(), "\n"), "messages ")
}

func TestNextSyncCorrectsArchivedMessages(t *testing.T) {
	t.Parallel()
	for _, manual := range []bool{false, true} {
		name := "sync"
		if manual {
			name = "repair_before_sync"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			at := now()
			week := at.Add(-artifactWindow).Unix()
			day := at.Add(-24 * time.Hour).Unix()
			note := agentMessage(101, week-600, "Ask the warehouse.")
			note["private"] = true
			notice := chatwootapi.Message(102, week-500, nil)
			notice["message_type"] = 2
			failed := agentMessage(103, week-300, "Can you confirm delivery?")
			failed["status"] = "failed"
			reply := agentMessage(104, day-300, "Your parcel has shipped.")
			recent := agentMessage(105, week+300, "Delivery attempted.")
			recent["status"] = "failed"
			retry := agentMessage(106, at.Add(-5*24*time.Hour).Unix(), "Can you confirm delivery?")
			retry["status"] = "failed"
			sent := agentMessage(107, day+300, "Parcel update.")
			api := newContractAPI(t, 20, []map[string]any{note, notice, failed, reply, recent, retry, sent})
			imp, source := contractRegister(t, st, api)
			opts := ImportOptions{InboxID: 7, IncludePrivate: true, SelfAgentIDs: []int64{8}}
			_, err := imp.Import(ctx, opts)
			require.NoError(t, err)
			api.TakeRequests()
			state := savedState(t, st, source)
			clear(state.Conversations)
			cursor, err := state.marshal()
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE sync_runs SET cursor_after = ?"), cursor)
			require.NoError(t, err)
			_, err = st.DB().ExecContext(ctx, "UPDATE messages SET is_sent = TRUE")
			require.NoError(t, err)
			key := rederive.LedgerKey(SourceType, source.Identifier, "v1")
			_, err = st.DB().ExecContext(ctx, st.Rebind("DELETE FROM applied_migrations WHERE name = ?"), key)
			require.NoError(t, err)
			id := contractArchivedMessageID(t, st, "101")
			_, err = st.DB().ExecContext(ctx, st.Rebind("UPDATE message_raw SET raw_data = ? WHERE message_id = ?"), []byte("{"), id)
			require.NoError(t, err)
			projector, err := activity.NewProjector(activityrepo.New(st), activity.Options{Timezone: "UTC", BatchSize: 10, MaxDirectCounterparts: 25})
			require.NoError(t, err)
			oldEvents := func() int {
				_, err := projector.RunOnce(ctx)
				require.NoError(t, err)
				var n int
				require.NoError(t, st.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM activity_events
					WHERE message_id IN (SELECT id FROM messages WHERE source_message_id IN ('101','102','103'))`).Scan(&n))
				return n
			}
			require.Positive(t, oldEvents())
			if manual {
				_, err = rederive.Run(ctx, st, SourceType, source.Identifier, source.ID, nil)
				require.NoError(t, err)
			}
			api.Mu.Lock()
			retry["status"], sent["status"] = "delivered", "failed"
			api.Mu.Unlock()
			_, err = imp.Import(ctx, opts)
			require.NoError(t, err)
			var reads []string
			for _, request := range api.TakeRequests() {
				if strings.HasPrefix(request, "messages ") {
					reads = append(reads, request)
				}
			}
			assert.Equal(t, []string{"messages 42 105 108"}, reads)
			assert.Zero(t, oldEvents())
			rows, err := st.StoredMessagesContext(ctx, source.ID, "chatwoot_json", []string{"101", "102", "103", "104", "105", "106", "107"})
			require.NoError(t, err)
			require.Len(t, rows, 7)
			for id, row := range rows {
				assert.True(t, row.IsSent.Valid)
				assert.Equal(t, id == "104" || id == "106", row.IsSent.Bool, id)
			}
			checkRequest(t, st, loops.AwaitingReply)
		})
	}
}
