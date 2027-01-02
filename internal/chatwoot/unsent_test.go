package chatwoot

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/loops"
	"go.kenn.io/msgvault/internal/rederive"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/chatwootapi"
)

func agentMessage(id, at int64, content string) map[string]any {
	m := chatwootapi.Message(id, at, map[string]any{"id": int64(8), "type": "user", "email": "owner@example.com"})
	m["message_type"], m["content"] = 1, content
	return m
}

func outgoingSurvey(id, at int64) map[string]any {
	m := chatwootapi.Message(id, at, nil)
	m["message_type"], m["content_type"], m["content"] = 1, "input_csat", "How was your experience?"
	return m
}

func automationMessage(id, at int64) map[string]any {
	m := chatwootapi.Message(id, at, nil)
	m["message_type"], m["content_attributes"] = 1, map[string]any{"automation_rule_id": 9}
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
	for _, tc := range []struct {
		name     string
		messages []map[string]any
		want     string
	}{
		{"private_note", []map[string]any{customer, note}, loops.ReplyOwed},
		{"system_notice", []map[string]any{question, notice}, loops.AwaitingReply},
		{"greeting", []map[string]any{customer, greeting}, loops.ReplyOwed},
		{"survey", []map[string]any{question, survey}, loops.AwaitingReply},
		{"whatsapp_survey", []map[string]any{question, outgoingSurvey(102, at+1)}, loops.AwaitingReply},
		{"automation", []map[string]any{question, automationMessage(102, at+1)}, loops.AwaitingReply},
		{"agent_reply", []map[string]any{customer, agentMessage(102, at+1, "Your refund is approved.")}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			imp, _ := contractRegister(t, st, newContractAPI(t, 20, tc.messages))
			_, err := imp.Import(ctx, ImportOptions{InboxID: 7, IncludePrivate: true, SelfAgentIDs: []int64{8}})
			require.NoError(t, err)
			checkRequest(t, st, tc.want)
		})
	}
}

func TestDeliveryChecksSkipMergedReplies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	reply := agentMessage(102, now().Add(-time.Hour).Unix(), "Your parcel has shipped.")
	reply["status"] = "sent"
	from, src := contractRegister(t, st, newContractAPI(t, 20, []map[string]any{reply}))
	opts := ImportOptions{InboxID: 7}
	_, err := from.Import(ctx, opts)
	require.NoError(t, err)

	into, dst := contractRegister(t, st, newContractAPI(t, 20, nil))
	merged, err := st.MergeSourcesContext(ctx, store.MergeSourcesRequest{FromSourceID: src.ID, IntoSourceID: dst.ID})
	require.NoError(t, err)
	require.EqualValues(t, 1, merged.MessagesMoved)
	_, err = into.Import(ctx, opts)
	require.NoError(t, err)
}

func TestDeliveryStatusChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		age      time.Duration
		statuses []string
	}{
		{"failed_send", 5 * 24 * time.Hour, []string{"failed", "delivered"}},
		{"sent_then_failed", time.Hour, []string{"sent", "failed", "sent", "failed", "read"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at := now().Add(-tc.age).Unix()
			m := agentMessage(102, at, "Can you confirm delivery?")
			api := newContractAPI(t, 20, []map[string]any{m})
			api.ActivityAt[42] = at
			st := testutil.NewTestStore(t)
			imp, _ := contractRegister(t, st, api)
			opts := ImportOptions{InboxID: 7, SelfAgentIDs: []int64{8}}
			for i, status := range tc.statuses {
				api.Mu.Lock()
				m["status"] = status
				api.Mu.Unlock()
				_, err := imp.Import(t.Context(), opts)
				require.NoError(t, err)
				requests := api.TakeRequests()
				if i > 0 {
					assert.Contains(t, requests, "messages 42 102 103")
				}
				if status == "failed" {
					checkRequest(t, st, "")
				} else {
					checkRequest(t, st, loops.AwaitingReply)
				}
			}
			_, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			assert.NotContains(t, strings.Join(api.TakeRequests(), "\n"), "messages ")
		})
	}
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
			retry := agentMessage(106, week+300, "Can you confirm delivery?")
			retry["status"] = "failed"
			sent := agentMessage(107, day+300, "Parcel update.")
			question := chatwootapi.Message(108, day+400, nil)
			question["message_type"], question["sender_id"], question["sender_type"] = 1, 8, "user"
			question["content"], question["status"] = "Can you confirm delivery?", "delivered"
			api := newContractAPI(t, 20, []map[string]any{note, notice, failed, reply, retry, sent,
				question, outgoingSurvey(109, day+500), automationMessage(110, day+600)})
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
			if manual {
				before, err := st.DerivedDataRevisionContext(ctx)
				require.NoError(t, err)
				summary, err := rederive.Run(ctx, st, SourceType, source.Identifier, source.ID, nil)
				require.NoError(t, err)
				assert.Equal(t, summary.MessageMetadataRewritten, summary.MessagesScanned)
				assert.EqualValues(t, 6, summary.MessageMetadataRewritten)
				after, err := st.DerivedDataRevisionContext(ctx)
				require.NoError(t, err)
				assert.Greater(t, after, before)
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
			assert.Equal(t, []string{"messages 42 106 108"}, reads)
			rows, err := st.StoredMessagesContext(ctx, source.ID, "chatwoot_json", []string{"101", "102", "103", "104", "106", "107", "108", "109", "110"})
			require.NoError(t, err)
			require.Len(t, rows, 9)
			for id, row := range rows {
				assert.True(t, row.IsSent.Valid)
				assert.Equal(t, id == "104" || id == "106" || id == "108", row.IsSent.Bool, id)
			}
			checkRequest(t, st, loops.AwaitingReply)
		})
	}
}
