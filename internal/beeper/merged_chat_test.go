package beeper

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type storedBeeperMessage struct {
	sourceIdentifier string
	sourceMessageID  string
	body             string
	deleted          bool
}

func queryStoredBeeperMessages(t *testing.T, st *store.Store) []storedBeeperMessage {
	t.Helper()
	rows, err := st.DB().QueryContext(t.Context(), `
		SELECT s.identifier, m.source_message_id, COALESCE(mb.body_text, ''), m.deleted_from_source_at IS NOT NULL
		FROM messages m
		JOIN sources s ON s.id = m.source_id
		LEFT JOIN message_bodies mb ON mb.message_id = m.id
		ORDER BY m.source_message_id, s.identifier`)
	require.NoError(t, err)
	defer func() { _ = rows.Close() }()
	var got []storedBeeperMessage
	for rows.Next() {
		var r storedBeeperMessage
		require.NoError(t, rows.Scan(&r.sourceIdentifier, &r.sourceMessageID, &r.body, &r.deleted))
		got = append(got, r)
	}
	require.NoError(t, rows.Err())
	return got
}

// TestMergedChatMessagesArchivedOncePerAccount verifies that a Beeper merge
// container listed under the Beeper account and each member account archives
// each member message only under its owning account's source, leaves the
// Beeper account's container empty unless it has native Beeper messages, and
// omits messages from accounts that are excluded or not synced.
func TestMergedChatMessagesArchivedOncePerAccount(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	base := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	f := newFakeBeeper(t)
	f.addChat(&fakeChat{
		ID:               "!merged-container:example.test",
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp", "signal", "telegram"},
		Merge: &ChatMerge{
			ChatIDs:       []string{"!wa-member:example.test", "!sig-member:example.test", "!tg-member:example.test"},
			DefaultChatID: "!wa-member:example.test",
		},
		Network:      "Beeper",
		Title:        "Casey Example",
		Type:         "single",
		LastActivity: base.Add(4 * time.Minute),
		Participants: []map[string]any{
			{"id": "@self:example.test", "fullName": "Self Example", "isSelf": true},
			{"id": "@peer:example.test", "fullName": "Casey Example", "phoneNumber": "+15550100123"},
		},
		Msgs: []fakeMsg{
			{
				ID: "101", ChatID: "!wa-member:example.test", AccountID: "whatsapp",
				SortKey: 101, Timestamp: base,
				Text: "hello from whatsapp", SenderID: "@peer:example.test", SenderName: "Casey Example",
			},
			{
				ID: "102", ChatID: "!sig-member:example.test", AccountID: "signal",
				SortKey: 102, Timestamp: base.Add(time.Minute),
				Text: "hello from signal", SenderID: "@peer:example.test", SenderName: "Casey Example",
			},
			{
				ID: "103", ChatID: "!wa-member:example.test", AccountID: "whatsapp",
				SortKey: 103, Timestamp: base.Add(2 * time.Minute),
				Text: "reply on whatsapp", SenderID: "@self:example.test", SenderName: "Self Example", IsSender: true,
			},
			{
				ID: "104", ChatID: "!sig-member:example.test", AccountID: "signal",
				SortKey: 104, Timestamp: base.Add(3 * time.Minute),
				Text: "reply on signal", SenderID: "@self:example.test", SenderName: "Self Example", IsSender: true,
			},
			{
				ID: "105", ChatID: "!tg-member:example.test", AccountID: "telegram",
				SortKey: 105, Timestamp: base.Add(4 * time.Minute),
				Text: "excluded telegram message", SenderID: "@peer:example.test", SenderName: "Casey Example",
			},
		},
	})
	// Non-merged single-account chat must continue archiving every message.
	f.addChat(&fakeChat{
		ID:           "!plain-signal:example.test",
		AccountID:    "signal",
		Network:      "Signal",
		Title:        "Dana Example",
		Type:         "single",
		LastActivity: base.Add(5 * time.Minute),
		Participants: []map[string]any{
			{"id": "@self:example.test", "fullName": "Self Example", "isSelf": true},
			{"id": "@dana:example.test", "fullName": "Dana Example"},
		},
		Msgs: []fakeMsg{
			{
				ID: "201", SortKey: 201, Timestamp: base.Add(5 * time.Minute),
				Text: "plain signal message", SenderID: "@dana:example.test", SenderName: "Dana Example",
			},
		},
	})

	imp, st, closeServer := newTestImporter(t, f)
	defer closeServer()

	// Sync whatsapp, signal, and beeper (telegram is excluded / not synced).
	waSum, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	sigSum, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal", NoMedia: true})
	requirements.NoError(err)
	beeperSum, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)

	assertions.EqualValues(2, waSum.MessagesAdded)
	assertions.EqualValues(3, sigSum.MessagesAdded) // 2 merged signal + 1 plain signal
	assertions.EqualValues(0, beeperSum.MessagesAdded)

	assertions.Equal([]storedBeeperMessage{
		{sourceIdentifier: "whatsapp", sourceMessageID: "101", body: "hello from whatsapp"},
		{sourceIdentifier: "signal", sourceMessageID: "102", body: "hello from signal"},
		{sourceIdentifier: "whatsapp", sourceMessageID: "103", body: "reply on whatsapp"},
		{sourceIdentifier: "signal", sourceMessageID: "104", body: "reply on signal"},
		{sourceIdentifier: "signal", sourceMessageID: "201", body: "plain signal message"},
	}, queryStoredBeeperMessages(t, st))

	// Anchors must only reference messages belonging to the synced account;
	// beeper archived zero messages and must remain re-syncable without error.
	waState, err := imp.loadResumeState(t.Context(), waSum.SourceID, false)
	requirements.NoError(err)
	requirements.Len(waState.Anchors, 1)
	assertions.Equal("103", waState.Anchors[0].MessageID)

	beeperState, err := imp.loadResumeState(t.Context(), beeperSum.SourceID, false)
	requirements.NoError(err)
	assertions.Empty(beeperState.Anchors)

	beeperSecond, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(0, beeperSecond.MessagesAdded)
}

// TestMergedChatKeepsMessageWithoutAccountID verifies that a message returned
// through a merge container without an accountID is kept rather than dropped.
func TestMergedChatKeepsMessageWithoutAccountID(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	base := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	f := newFakeBeeper(t)
	f.addChat(&fakeChat{
		ID:               "!merged-missing-acct:example.test",
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp"},
		Merge: &ChatMerge{
			ChatIDs: []string{"!wa-member:example.test"},
		},
		Network:      "Beeper",
		Title:        "Missing AccountID",
		Type:         "single",
		LastActivity: base.Add(time.Minute),
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer:example.test", "fullName": "Peer"},
		},
		Msgs: []fakeMsg{
			{
				ID: "301", ChatID: "!wa-member:example.test", OmitAccountID: true,
				SortKey: 301, Timestamp: base,
				Text: "message without accountID", SenderID: "@peer:example.test", SenderName: "Peer",
			},
			{
				ID: "302", ChatID: "!sig-member:example.test", AccountID: "signal",
				SortKey: 302, Timestamp: base.Add(time.Minute),
				Text: "signal only", SenderID: "@peer:example.test", SenderName: "Peer",
			},
		},
	})

	imp, st, closeServer := newTestImporter(t, f)
	defer closeServer()

	waSum, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(1, waSum.MessagesAdded)
	assertions.Equal([]storedBeeperMessage{
		{sourceIdentifier: "whatsapp", sourceMessageID: "301", body: "message without accountID"},
	}, queryStoredBeeperMessages(t, st))
}

// TestMergedChatBackfillWalksPastOtherAccountPages verifies that backfill keeps
// paging past pages consisting solely of another member account's messages and
// still primes the incremental cursor at the container head.
func TestMergedChatBackfillWalksPastOtherAccountPages(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	base := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	f := newFakeBeeper(t)
	f.pageSize = 2
	f.addChat(&fakeChat{
		ID:               "!merged-paged:example.test",
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp", "signal"},
		Merge: &ChatMerge{
			ChatIDs: []string{"!wa-paged:example.test", "!sig-paged:example.test"},
		},
		Network:      "Beeper",
		Title:        "Paged Merge",
		Type:         "single",
		LastActivity: base.Add(5 * time.Minute),
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer:example.test", "fullName": "Peer"},
		},
		Msgs: []fakeMsg{
			{ID: "10", ChatID: "!wa-paged:example.test", AccountID: "whatsapp", SortKey: 10, Timestamp: base, Text: "wa oldest", SenderID: "@peer:example.test"},
			{ID: "11", ChatID: "!wa-paged:example.test", AccountID: "whatsapp", SortKey: 11, Timestamp: base.Add(time.Minute), Text: "wa older", SenderID: "@peer:example.test"},
			{ID: "12", ChatID: "!sig-paged:example.test", AccountID: "signal", SortKey: 12, Timestamp: base.Add(2 * time.Minute), Text: "sig 1", SenderID: "@peer:example.test"},
			{ID: "13", ChatID: "!sig-paged:example.test", AccountID: "signal", SortKey: 13, Timestamp: base.Add(3 * time.Minute), Text: "sig 2", SenderID: "@peer:example.test"},
			{ID: "14", ChatID: "!sig-paged:example.test", AccountID: "signal", SortKey: 14, Timestamp: base.Add(4 * time.Minute), Text: "sig 3", SenderID: "@peer:example.test"},
			{ID: "15", ChatID: "!sig-paged:example.test", AccountID: "signal", SortKey: 15, Timestamp: base.Add(5 * time.Minute), Text: "sig newest", SenderID: "@peer:example.test"},
		},
	})

	imp, st, closeServer := newTestImporter(t, f)
	defer closeServer()

	waSum, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(2, waSum.MessagesAdded)
	assertions.Equal([]storedBeeperMessage{
		{sourceIdentifier: "whatsapp", sourceMessageID: "10", body: "wa oldest"},
		{sourceIdentifier: "whatsapp", sourceMessageID: "11", body: "wa older"},
	}, queryStoredBeeperMessages(t, st))

	waState, err := imp.loadResumeState(t.Context(), waSum.SourceID, false)
	requirements.NoError(err)
	cs := waState.Chats["!merged-paged:example.test"]
	requirements.NotNil(cs)
	assertions.True(cs.Done)
	assertions.Equal("15", cs.Newest, "head cursor should advance past other-account head pages")
	assertions.Equal("10", cs.Oldest)
}

// TestMergedChatIncrementalReconcileAndReactions verifies that incremental
// syncs, 24h reconciliation (edits/deletions), and reaction refreshes in a
// merge container stay scoped to each member account.
func TestMergedChatIncrementalReconcileAndReactions(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	now := time.Now().UTC().Truncate(time.Second)
	oldBase := now.Add(-48 * time.Hour)
	recentBase := now.Add(-2 * time.Hour)

	f := newFakeBeeper(t)
	chatID := "!merged-inc:example.test"
	f.addChat(&fakeChat{
		ID:               chatID,
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp", "signal"},
		Merge: &ChatMerge{
			ChatIDs: []string{"!wa-inc:example.test", "!sig-inc:example.test"},
		},
		Network:      "Beeper",
		Title:        "Incremental Merge",
		Type:         "single",
		LastActivity: recentBase.Add(time.Minute),
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer:example.test", "fullName": "Peer"},
		},
		Msgs: []fakeMsg{
			{ID: "400", ChatID: "!wa-inc:example.test", AccountID: "whatsapp", SortKey: 400, Timestamp: oldBase, Text: "old wa target", SenderID: "@peer:example.test"},
			{ID: "401", ChatID: "!wa-inc:example.test", AccountID: "whatsapp", SortKey: 401, Timestamp: recentBase, Text: "recent wa v1", SenderID: "@peer:example.test"},
			{ID: "402", ChatID: "!sig-inc:example.test", AccountID: "signal", SortKey: 402, Timestamp: recentBase.Add(time.Minute), Text: "recent sig v1", SenderID: "@peer:example.test"},
		},
	})

	imp, st, closeServer := newTestImporter(t, f)
	defer closeServer()

	wa1, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	sig1, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal", NoMedia: true})
	requirements.NoError(err)
	beeper1, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(2, wa1.MessagesAdded)
	assertions.EqualValues(1, sig1.MessagesAdded)
	assertions.EqualValues(0, beeper1.MessagesAdded)

	// Append new messages for whatsapp, signal, and native beeper, edit 401,
	// delete 402, and add two REACTION events targeting 400 (one carrying
	// accountID="whatsapp", one omitting accountID).
	f.mu.Lock()
	ch := f.chats[0]
	editedAt := recentBase.Add(10 * time.Minute)
	ch.Msgs[0].Reactions = []map[string]any{
		{"id": "@self:example.test", "reactionKey": "👍", "participantID": "@self:example.test", "emoji": true},
	}
	ch.Msgs[1].Text = "recent wa v2"
	ch.Msgs[1].EditedTimestamp = &editedAt
	ch.Msgs[2].IsDeleted = true
	f.mu.Unlock()

	f.appendMsg(chatID, fakeMsg{
		ID: "403", ChatID: "!wa-inc:example.test", AccountID: "whatsapp",
		SortKey: 403, Timestamp: recentBase.Add(2 * time.Minute),
		Text: "new wa message", SenderID: "@peer:example.test",
	})
	f.appendMsg(chatID, fakeMsg{
		ID: "404", ChatID: "!sig-inc:example.test", AccountID: "signal",
		SortKey: 404, Timestamp: recentBase.Add(3 * time.Minute),
		Text: "new sig message", SenderID: "@peer:example.test",
	})
	f.appendMsg(chatID, fakeMsg{
		ID: "405", ChatID: "!beeper-inc:example.test", AccountID: "beeper",
		SortKey: 405, Timestamp: recentBase.Add(4 * time.Minute),
		Text: "new native beeper message", SenderID: "@peer:example.test",
	})
	f.appendMsg(chatID, fakeMsg{
		ID: "406", ChatID: "!wa-inc:example.test", AccountID: "whatsapp",
		SortKey: 406, Timestamp: recentBase.Add(5 * time.Minute),
		Type: "REACTION", LinkedMessageID: "400", SenderID: "@self:example.test",
	})
	f.appendMsg(chatID, fakeMsg{
		ID: "407", ChatID: "!wa-inc:example.test", OmitAccountID: true,
		SortKey: 407, Timestamp: recentBase.Add(6 * time.Minute),
		Type: "REACTION", LinkedMessageID: "400", SenderID: "@self:example.test",
	})

	f.resetRequests()
	sig2, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(1, sig2.MessagesAdded, "signal should add only 404")
	assertions.EqualValues(0, sig2.MessagesUpdated, "signal must not update whatsapp's edited 401")
	assertions.EqualValues(0, sig2.ReactionsRefreshed, "signal must not refresh whatsapp target 400")
	// Reaction 406 carried accountID="whatsapp" so signal must skip it; reaction
	// 407 omitted accountID so signal fetched 400 once and rejected it by target
	// accountID rather than archiving 400 under signal.
	sigReqs := f.requests()
	get400Count := 0
	for _, req := range sigReqs {
		if strings.HasSuffix(req, "/messages/400") {
			get400Count++
		}
	}
	assertions.Equal(1, get400Count, "signal should skip whatsapp-owned reaction 406 and only probe 407's target")

	wa2, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(1, wa2.MessagesAdded, "whatsapp should add only 403")
	assertions.EqualValues(3, wa2.MessagesUpdated, "whatsapp should update edited 401 and reaction-refreshed 400 (406 & 407)")
	assertions.EqualValues(2, wa2.ReactionsRefreshed)

	beeper2, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(1, beeper2.MessagesAdded, "beeper should add native beeper message 405")

	assertions.Equal([]storedBeeperMessage{
		{sourceIdentifier: "whatsapp", sourceMessageID: "400", body: "old wa target"},
		{sourceIdentifier: "whatsapp", sourceMessageID: "401", body: "recent wa v2"},
		{sourceIdentifier: "signal", sourceMessageID: "402", body: "recent sig v1", deleted: true},
		{sourceIdentifier: "whatsapp", sourceMessageID: "403", body: "new wa message"},
		{sourceIdentifier: "signal", sourceMessageID: "404", body: "new sig message"},
		{sourceIdentifier: "beeper", sourceMessageID: "405", body: "new native beeper message"},
	}, queryStoredBeeperMessages(t, st))

	// Verify reaction landed on whatsapp's message 400.
	var reactionCount int
	requirements.NoError(st.DB().QueryRowContext(t.Context(), st.Rebind(`
		SELECT COUNT(*) FROM reactions r
		JOIN messages m ON m.id = r.message_id
		WHERE m.source_id = ? AND m.source_message_id = '400'`), wa1.SourceID).Scan(&reactionCount))
	assertions.Equal(1, reactionCount)
}

// TestMergedChatTailScanIgnoresOtherAccountHistory verifies that tail scans on
// a completed merged chat do not reopen an account when older history belongs
// to another member account, and do reopen the owning account.
func TestMergedChatTailScanIgnoresOtherAccountHistory(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	base := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	f := newFakeBeeper(t)
	chatID := "!merged-tail:example.test"
	f.addChat(&fakeChat{
		ID:               chatID,
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp", "signal"},
		Merge: &ChatMerge{
			ChatIDs: []string{"!wa-tail:example.test", "!sig-tail:example.test"},
		},
		Network:       "Beeper",
		Title:         "Tail Scan Merge",
		Type:          "single",
		LastActivity:  base.Add(2 * time.Minute),
		TailCountdown: true,
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer:example.test", "fullName": "Peer"},
		},
		Msgs: []fakeMsg{
			{ID: "502", ChatID: "!sig-tail:example.test", AccountID: "signal", SortKey: 502, Timestamp: base.Add(time.Minute), Text: "sig initial", SenderID: "@peer:example.test"},
			{ID: "503", ChatID: "!wa-tail:example.test", AccountID: "whatsapp", SortKey: 503, Timestamp: base.Add(2 * time.Minute), Text: "wa initial", SenderID: "@peer:example.test"},
		},
	})

	imp, st, closeServer := newTestImporter(t, f)
	defer closeServer()

	member := &fakeChat{ID: "!wa-tail:example.test", Type: "single", AccountID: "whatsapp", SearchAccountID: "detail-only",
		MergedIntoChatID: chatID, Participants: []map[string]any{{"id": "@first:example.test"}}}
	f.addChat(member)
	wa1, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	sig1, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal", NoMedia: true})
	requirements.NoError(err)
	requirements.Len(rosterMembers(t, st, wa1.SourceID, member.ID), 1)
	f.mu.Lock()
	member.Participants = append(member.Participants, map[string]any{"id": "@joined:example.test"})
	f.mu.Unlock()

	// Beeper backfills an older Signal message behind both accounts' Oldest
	// cursor. Backdate LastTailScan so the next sync runs a tail scan.
	f.prependMsgs(chatID, fakeMsg{
		ID: "501", ChatID: "!sig-tail:example.test", AccountID: "signal",
		SortKey: 501, Timestamp: base, Text: "sig backfilled older", SenderID: "@peer:example.test",
	})
	oldScan := formatWatermark(time.Now().Add(-48 * time.Hour))
	for _, srcID := range []int64{wa1.SourceID, sig1.SourceID} {
		state, lerr := imp.loadResumeState(t.Context(), srcID, false)
		requirements.NoError(lerr)
		state.LastTailScan = oldScan
		state.ListWatermark = formatWatermark(time.Now()) // Force a tail-only visit.
		blob, merr := state.Marshal()
		requirements.NoError(merr)
		var runID int64
		requirements.NoError(st.DB().QueryRowContext(t.Context(),
			st.Rebind(`SELECT id FROM sync_runs WHERE source_id = ? AND status = 'completed' ORDER BY id DESC LIMIT 1`), srcID).Scan(&runID))
		_, uerr := st.DB().ExecContext(t.Context(),
			st.Rebind(`UPDATE sync_runs SET cursor_after = ? WHERE id = ?`), blob, runID)
		requirements.NoError(uerr)
	}

	wa2, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	assertions.Len(rosterMembers(t, st, wa1.SourceID, member.ID), 2, "quiet tail scans refresh member evidence")
	assertions.EqualValues(0, wa2.ChatsReopened, "older signal history must not reopen whatsapp")
	assertions.EqualValues(0, wa2.MessagesAdded)

	sig2, err := imp.Import(t.Context(), ImportOptions{AccountID: "signal", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(1, sig2.ChatsReopened, "older signal history must reopen signal")
	assertions.EqualValues(1, sig2.MessagesAdded)

	assertions.Equal([]storedBeeperMessage{
		{sourceIdentifier: "signal", sourceMessageID: "501", body: "sig backfilled older"},
		{sourceIdentifier: "signal", sourceMessageID: "502", body: "sig initial"},
		{sourceIdentifier: "whatsapp", sourceMessageID: "503", body: "wa initial"},
	}, queryStoredBeeperMessages(t, st))
}

// TestMergedChatReanchorMatchesAccountMessagesOnly verifies that post-reinstall
// re-anchoring on a merged chat matches only the account's own messages and
// ignores other member accounts' messages interleaved in the overlap window.
func TestMergedChatReanchorMatchesAccountMessagesOnly(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	base := time.Now().Add(-72 * time.Hour).UTC().Truncate(time.Second)
	chatID := "!merged-reanchor:example.test"
	f := newFakeBeeper(t)
	f.addChat(&fakeChat{
		ID:               chatID,
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp", "signal"},
		Merge: &ChatMerge{
			ChatIDs: []string{"!wa-reanchor:example.test", "!sig-reanchor:example.test"},
		},
		Network:      "Beeper",
		Title:        "Reanchor Merge",
		Type:         "single",
		LastActivity: base.Add(3 * time.Minute),
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer:example.test", "fullName": "Peer", "phoneNumber": "+15550100999"},
		},
		Msgs: []fakeMsg{
			{ID: "601", ChatID: "!wa-reanchor:example.test", AccountID: "whatsapp", SortKey: 601, Timestamp: base, Text: "wa one", SenderID: "@peer:example.test"},
			{ID: "602", ChatID: "!sig-reanchor:example.test", AccountID: "signal", SortKey: 602, Timestamp: base.Add(time.Minute), Text: "sig one", SenderID: "@peer:example.test"},
			{ID: "603", ChatID: "!wa-reanchor:example.test", AccountID: "whatsapp", SortKey: 603, Timestamp: base.Add(2 * time.Minute), Text: "wa two", SenderID: "@self:example.test", IsSender: true},
			{ID: "604", ChatID: "!sig-reanchor:example.test", AccountID: "signal", SortKey: 604, Timestamp: base.Add(3 * time.Minute), Text: "sig two", SenderID: "@self:example.test", IsSender: true},
		},
	})

	imp, st, closeServer := newTestImporter(t, f)
	defer closeServer()

	const member = "!wa-reanchor:example.test"
	f.addChat(&fakeChat{ID: member, AccountID: "whatsapp", SearchAccountID: "detail-only", Type: "single", MergedIntoChatID: chatID})
	waSum, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	requirements.EqualValues(2, waSum.MessagesAdded)

	// Simulate Beeper reinstall reassigning every message ID.
	f.mu.Lock()
	ch := f.chats[0]
	ch.Msgs = slices.Clone(ch.Msgs)
	ch.Msgs[0].ID, ch.Msgs[0].SortKey = "9001", 9001
	ch.Msgs[1].ID, ch.Msgs[1].SortKey = "9002", 9002
	ch.Msgs[2].ID, ch.Msgs[2].SortKey = "9003", 9003
	ch.Msgs[3].ID, ch.Msgs[3].SortKey = "9004", 9004
	f.mu.Unlock()

	// Explicit anchor pointing at a Signal message must be rejected for whatsapp.
	_, err = imp.Reanchor(t.Context(), ReanchorOptions{
		AccountID: "whatsapp",
		Resolutions: map[string]AnchorResolution{
			chatID: {Kind: AnchorResolutionMessage, LiveMessageID: "9002"},
		},
	})
	requirements.Error(err)
	assertions.Contains(err.Error(), "belongs to account")

	// Automatic reanchor must match whatsapp's two messages cleanly despite the
	// interleaved Signal messages in the overlap window.
	report, err := imp.Reanchor(t.Context(), ReanchorOptions{AccountID: "whatsapp", Apply: true})
	requirements.NoError(err)
	assertions.True(report.Applied)
	assertions.Equal(1, report.MatchedChats)
	assertions.Equal(0, report.UnresolvedChats)
	assertions.EqualValues(2, report.MessagesRekeyed)
	state, err := imp.loadResumeState(t.Context(), waSum.SourceID, false)
	requirements.NoError(err)
	requirements.NotNil(state.Chats[member])
	assertions.Equal(chatID, state.Chats[member].MemberOf)

	// Verify a follow-up sync adds only a newly arriving whatsapp message.
	f.appendMsg(chatID, fakeMsg{
		ID: "9005", ChatID: "!sig-reanchor:example.test", AccountID: "signal",
		SortKey: 9005, Timestamp: base.Add(4 * time.Minute), Text: "sig three", SenderID: "@peer:example.test",
	})
	f.appendMsg(chatID, fakeMsg{
		ID: "9006", ChatID: "!wa-reanchor:example.test", AccountID: "whatsapp",
		SortKey: 9006, Timestamp: base.Add(5 * time.Minute), Text: "wa three", SenderID: "@peer:example.test",
	})
	waAfter, err := imp.Import(t.Context(), ImportOptions{AccountID: "whatsapp", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(1, waAfter.MessagesAdded)

	var ids []string
	rows, err := st.DB().QueryContext(t.Context(),
		st.Rebind(`SELECT source_message_id FROM messages WHERE source_id = ? ORDER BY source_message_id`), waSum.SourceID)
	requirements.NoError(err)
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id sql.NullString
		requirements.NoError(rows.Scan(&id))
		ids = append(ids, id.String)
	}
	requirements.NoError(rows.Err())
	assertions.Equal([]string{"9001", "9003", "9006"}, ids)
}

// TestMergedChatQuietRunDoesNotArmOtherAccountAnchor verifies that when a
// Beeper account holds only merge containers and a later incremental run (or
// media backfill) does not list an older quiet container, rearmAnchors still
// remembers the chat is merged and does not arm an anchor on another account's
// message — avoiding a false ErrNeedsReanchor if that message is later deleted.
func TestMergedChatQuietRunDoesNotArmOtherAccountAnchor(t *testing.T) {
	t.Parallel()
	requirements := require.New(t)
	assertions := assert.New(t)

	now := time.Now().UTC().Truncate(time.Second)
	f := newFakeBeeper(t)
	quietChatID := "!merged-quiet:example.test"
	activeChatID := "!merged-active:example.test"
	f.addChat(&fakeChat{
		ID:               quietChatID,
		AccountID:        "beeper",
		MemberAccountIDs: []string{"whatsapp"},
		Merge:            &ChatMerge{ChatIDs: []string{"!wa-quiet:example.test"}},
		Network:          "Beeper",
		Title:            "Quiet Merge",
		Type:             "single",
		LastActivity:     now.Add(-48 * time.Hour),
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer-a:example.test", "fullName": "Peer A"},
		},
		Msgs: []fakeMsg{
			{
				ID: "701", ChatID: "!wa-quiet:example.test", AccountID: "whatsapp",
				SortKey: 701, Timestamp: now.Add(-48 * time.Hour),
				Text: "whatsapp only", SenderID: "@peer-a:example.test",
			},
		},
	})
	f.addChat(&fakeChat{
		ID:               activeChatID,
		AccountID:        "beeper",
		MemberAccountIDs: []string{"signal"},
		Merge:            &ChatMerge{ChatIDs: []string{"!sig-active:example.test"}},
		Network:          "Beeper",
		Title:            "Active Merge",
		Type:             "single",
		LastActivity:     now.Add(-time.Hour),
		Participants: []map[string]any{
			{"id": "@self:example.test", "isSelf": true},
			{"id": "@peer-b:example.test", "fullName": "Peer B"},
		},
		Msgs: []fakeMsg{
			{
				ID: "702", ChatID: "!sig-active:example.test", AccountID: "signal",
				SortKey: 702, Timestamp: now.Add(-time.Hour),
				Text: "signal only", SenderID: "@peer-b:example.test",
			},
		},
	})

	imp, _, closeServer := newTestImporter(t, f)
	defer closeServer()

	// Run 1: full listing visits both containers, archives 0 messages on
	// beeper, records Merged=true in ChatState, and arms no anchors.
	sum1, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(0, sum1.MessagesAdded)
	state1, err := imp.loadResumeState(t.Context(), sum1.SourceID, false)
	requirements.NoError(err)
	assertions.Empty(state1.Anchors)
	requirements.NotNil(state1.Chats[quietChatID])
	assertions.True(state1.Chats[quietChatID].Merged)

	// Run 2: incremental listing returns only the recently active container;
	// quietChatID enters rearmAnchors only through saved SyncState.
	sum2, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)
	assertions.EqualValues(0, sum2.MessagesAdded)
	state2, err := imp.loadResumeState(t.Context(), sum2.SourceID, false)
	requirements.NoError(err)
	assertions.Empty(state2.Anchors, "quiet merged container must not arm an anchor from another account's message")

	// BackfillMedia calls rearmAnchors with chats=nil; it must also skip
	// other-account messages in saved merged containers.
	_, err = imp.BackfillMedia(t.Context(), ImportOptions{AccountID: "beeper", AttachmentsDir: t.TempDir()})
	requirements.NoError(err)
	stateAfterMedia, err := imp.loadResumeState(t.Context(), sum2.SourceID, false)
	requirements.NoError(err)
	assertions.Empty(stateAfterMedia.Anchors, "BackfillMedia must not arm an anchor from another account's message")

	// An interrupted --full sync writes a checkpoint before visiting chats; it
	// must preserve Merged so a subsequent BackfillMedia still refuses foreign
	// messages as anchors.
	f.setChatSearchFailure(true)
	_, err = imp.Import(t.Context(), ImportOptions{AccountID: "beeper", Full: true, NoMedia: true})
	requirements.Error(err)
	f.setChatSearchFailure(false)

	_, err = imp.BackfillMedia(t.Context(), ImportOptions{AccountID: "beeper", AttachmentsDir: t.TempDir()})
	requirements.NoError(err)
	stateAfterFullMedia, err := imp.loadResumeState(t.Context(), sum2.SourceID, false)
	requirements.NoError(err)
	assertions.Empty(stateAfterFullMedia.Anchors, "BackfillMedia after failed --full must not arm a foreign anchor")

	// Remove the quiet container's WhatsApp message (ordinary account churn).
	// Run 3 must still succeed without a false ErrNeedsReanchor pause.
	f.mu.Lock()
	f.chats[0].Msgs = nil
	f.mu.Unlock()

	sum3, err := imp.Import(t.Context(), ImportOptions{AccountID: "beeper", NoMedia: true})
	requirements.NoError(err)
	assertions.False(sum3.ReanchorRequired)
	assertions.EqualValues(0, sum3.MessagesAdded)
}

func TestMergedMemberRoutes(t *testing.T) {
	t.Parallel()
	const parent = "!container:example.test"
	const peer = "@member:example.test"
	f := newFakeBeeper(t)
	container := &fakeChat{
		ID: parent, AccountID: "beeper", Type: "single", MemberAccountIDs: []string{"work", "mobile"},
		Merge: &ChatMerge{}, LastActivity: time.Now().UTC(),
		Participants: []map[string]any{{"id": "@container-peer:example.test"}},
		Msgs: []fakeMsg{{ID: "42", AccountID: "work", SortKey: 42, Timestamp: time.Now().UTC(),
			SenderID: "@container-peer:example.test", Text: "merged message"}},
	}
	f.addChat(container)
	for _, account := range []string{"work", "work", "mobile"} {
		id := fmt.Sprintf("!member-%d:example.test", len(container.Merge.ChatIDs))
		container.Merge.ChatIDs = append(container.Merge.ChatIDs, id)
		f.addChat(&fakeChat{
			ID: id, AccountID: account, SearchAccountID: "detail-only", Type: "single", MergedIntoChatID: parent,
			Participants: []map[string]any{{"id": "@self:example.test", "isSelf": true}, {"id": peer, "fullName": "Member Example"}},
		})
	}
	provider := f.handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if account, ok := strings.CutPrefix(r.URL.Path, "/v1/accounts/"); ok {
			network := map[string]string{"work": "signal", "mobile": "whatsapp"}[account]
			writeJSON(t, w, map[string]any{"accountID": account, "status": "connected", "bridge": map[string]string{"type": network}})
			return
		}
		provider(w, r)
	}))
	t.Cleanup(srv.Close)
	st := testutil.NewSQLiteTestStore(t)
	imp := NewImporter(st, NewClient(srv.URL, testToken, 10000))
	syncAccount := func(account string, full bool) int64 {
		t.Helper()
		sum, err := imp.Import(t.Context(), ImportOptions{AccountID: account, NoMedia: true, Full: full})
		require.NoError(t, err)
		return sum.SourceID
	}
	work := syncAccount("work", false)
	person, _, err := st.CreatePersonFromParticipant(participantForBeeperUser(t, st, peer))
	require.NoError(t, err)
	mobile := syncAccount("mobile", false)
	ids := container.Merge.ChatIDs
	for source, want := range map[int64][]string{work: {parent, ids[0], ids[1]}, mobile: {parent, ids[2]}} {
		got, err := st.ListSourceConversationIDsContext(t.Context(), source)
		require.NoError(t, err)
		require.ElementsMatch(t, want, got)
	}
	query := store.PersonMessagingRouteQuery{PersonUID: person.VCardUID, SourceID: work, Network: "signal", Limit: 1}
	var observed time.Time
	for i := range 2 {
		page, err := st.GetPersonMessagingRoutesContext(t.Context(), query)
		require.NoError(t, err)
		require.Len(t, page.Routes.Items, 1)
		route := page.Routes.Items[0]
		require.NotNil(t, route.ObservedAt)
		if i == 0 {
			observed = *route.ObservedAt
		}
		assert.Equal(t, ids[i], route.ProviderChatID)
		assert.Equal(t, "work", route.AccountID)
		assert.Equal(t, parent, route.MergedIntoChatID)
		assert.Equal(t, "direct_chat", route.ConversationType)
		assert.Equal(t, "archive_verified", route.Status, route.Reasons)
		assert.Equal(t, i == 0, page.Routes.HasMore)
		query.AfterConversationID = page.Routes.NextAfterID
	}

	// Exercise actual admission against the imported rooms, without a provider.
	attempts := 0
	admit := func(source int64, room string) error {
		return st.WithChatDeliveryAdmissionContext(t.Context(), source, room, func(context.Context) error {
			attempts++
			return nil
		})
	}
	assert.Error(t, admit(work, ids[0]), "the default draft-only policy still applies")
	policy, err := st.GetDeliveryPolicyContext(t.Context(), store.DeliveryPolicyQuery{PersonUID: person.VCardUID})
	require.NoError(t, err)
	_, err = st.SetDeliveryPolicyContext(t.Context(), store.DeliveryPolicyWrite{
		PersonUID: person.VCardUID, ExpectedRevision: policy.Revision, Policy: store.DeliverySendAllowed,
		ScopeAcknowledgement: store.DeliveryPersonAllRoutes, Actor: "owner", Reason: "test",
	})
	require.NoError(t, err)
	assert.NoError(t, admit(work, ids[0]))
	assert.NoError(t, admit(work, ids[1]))
	assert.Error(t, admit(work, ids[2]))
	assert.Error(t, admit(work, parent))
	assert.Equal(t, 2, attempts)

	// Repeating discovery, including a full scan, must not promote detail-only
	// rooms into message or anchor candidates.
	syncAccount("work", true)
	for _, req := range f.requests() {
		for _, id := range ids {
			assert.NotContains(t, req, id+"/messages")
		}
	}
	require.Len(t, queryStoredBeeperMessages(t, st), 1)
	query.Limit, query.AfterConversationID = 10, 0
	routes := func() []store.MessagingRoute {
		t.Helper()
		page, err := st.GetPersonMessagingRoutesContext(t.Context(), query)
		require.NoError(t, err)
		require.Len(t, page.Routes.Items, 2)
		return page.Routes.Items
	}
	assert.True(t, routes()[0].ObservedAt.After(observed))

	f.setChatGetFailure(ids[0], true)
	f.mu.Lock()
	container.Merge.ChatIDs = []string{ids[0], ids[2]}
	f.mu.Unlock()
	syncAccount("work", false)
	got := routes()
	assert.Equal(t, "unresolved", got[0].Status)
	assert.Contains(t, got[0].Reasons, "membership_fetch_failed")
	assert.Equal(t, "unresolved", got[1].Status)
	assert.False(t, got[1].MembershipComplete)
	assert.Error(t, admit(work, ids[0]))
	assert.Error(t, admit(work, ids[1]))
	assert.Equal(t, 2, attempts)

	// Changing the reverse link cannot revalidate stale membership.
	f.setChatGetFailure(ids[0], false)
	f.mu.Lock()
	f.chats[1].MergedIntoChatID = "!other:example.test"
	f.mu.Unlock()
	syncAccount("work", false)
	assert.Equal(t, "unresolved", routes()[0].Status)

	// Once listed independently, a room can own its history again.
	f.mu.Lock()
	standalone := f.chats[1]
	standalone.SearchAccountID, standalone.MergedIntoChatID = "", ""
	standalone.LastActivity = time.Now().UTC()
	standalone.Msgs = []fakeMsg{{ID: "43", SortKey: 43, Timestamp: standalone.LastActivity, SenderID: peer, Text: "standalone"}}
	f.mu.Unlock()
	syncAccount("work", false)
	state, err := imp.loadResumeState(t.Context(), work, false)
	require.NoError(t, err)
	assert.Empty(t, state.Chats[ids[0]].MemberOf)
	assert.Len(t, queryStoredBeeperMessages(t, st), 2)
	assert.Equal(t, "archive_verified", routes()[0].Status)

	// A previously standalone room can become an unlisted member.
	f.mu.Lock()
	standalone.SearchAccountID, standalone.MergedIntoChatID = "detail-only", parent
	container.Merge.ChatIDs = []string{ids[0], ids[2]}
	container.LastActivity = time.Now().UTC().Add(time.Second)
	f.mu.Unlock()
	syncAccount("work", false)
	state, err = imp.loadResumeState(t.Context(), work, false)
	require.NoError(t, err)
	assert.Equal(t, parent, state.Chats[ids[0]].MemberOf)
	assert.Equal(t, parent, routes()[0].MergedIntoChatID)
	assert.Len(t, queryStoredBeeperMessages(t, st), 2)
}

func TestMergedMemberRosterProgress(t *testing.T) {
	t.Run("quiet scheduled discovery and recovery", func(t *testing.T) {
		f := newFakeBeeper(t)
		parent := &fakeChat{ID: "!quiet:example.test", AccountID: "beeper", MemberAccountIDs: []string{"work"}, Type: "single", Merge: &ChatMerge{}, LastActivity: time.Now().UTC()}
		f.addChat(parent)
		addRoom := func(i int) string {
			id := fmt.Sprintf("!quiet-room-%d:example.test", i)
			f.addChat(&fakeChat{ID: id, AccountID: "work", SearchAccountID: "detail-only", Type: "single", MergedIntoChatID: parent.ID, Participants: []map[string]any{{"id": "@peer:example.test"}}})
			f.mu.Lock()
			parent.Merge.ChatIDs = append(parent.Merge.ChatIDs, id)
			f.mu.Unlock()
			return id
		}
		for i := 0; i <= maxRosterRepairsPerRun; i++ {
			addRoom(i)
		}
		imp, st, closeServer := newTestImporter(t, f)
		t.Cleanup(closeServer)
		opts := ImportOptions{AccountID: "work", NoMedia: true, Scheduled: true}
		visit := func() int64 {
			t.Helper()
			sum, err := imp.Import(t.Context(), opts)
			require.NoError(t, err)
			require.Zero(t, sum.MessagesProcessed)
			return sum.SourceID
		}
		source := visit()
		ids, err := st.ListSourceConversationIDsContext(t.Context(), source)
		require.NoError(t, err)
		assert.Len(t, ids, maxRosterRepairsPerRun+1) // parent plus first batch
		visit()
		ids, err = st.ListSourceConversationIDsContext(t.Context(), source)
		require.NoError(t, err)
		assert.Len(t, ids, maxRosterRepairsPerRun+2)
		state, err := imp.loadResumeState(t.Context(), source, false)
		require.NoError(t, err)
		require.True(t, state.Chats[parent.ID].RosterWork.MemberFirst, "quiet completion must rearm member discovery")
		for _, id := range parent.Merge.ChatIDs {
			require.NotNil(t, state.Chats[id], id)
			assert.True(t, state.Chats[id].RosterWork.Verified, id)
		}
		added := addRoom(maxRosterRepairsPerRun + 1)
		visit()
		ids, err = st.ListSourceConversationIDsContext(t.Context(), source)
		require.NoError(t, err)
		assert.Contains(t, ids, added)
		// Remove and restore an existing member while the container remains quiet.
		f.mu.Lock()
		removed := parent.Merge.ChatIDs[0]
		parent.Merge.ChatIDs = append([]string(nil), parent.Merge.ChatIDs[1:]...)
		f.mu.Unlock()
		visit()
		state, err = imp.loadResumeState(t.Context(), source, false)
		require.NoError(t, err)
		assert.True(t, state.Chats[removed].Gone)
		f.mu.Lock()
		parent.Merge.ChatIDs = append(parent.Merge.ChatIDs, removed)
		f.mu.Unlock()
		for range 2 {
			visit()
		}
		state, err = imp.loadResumeState(t.Context(), source, false)
		require.NoError(t, err)
		assert.False(t, state.Chats[removed].Gone)
		assert.True(t, state.Chats[removed].RosterWork.Verified)
		assert.Empty(t, queryStoredBeeperMessages(t, st))
	})
	t.Parallel()
	f := newFakeBeeper(t)
	now := time.Now().UTC()
	parent := &fakeChat{
		ID: "!merged:example.test", AccountID: "beeper", MemberAccountIDs: []string{"signal"},
		Type: "single", Merge: &ChatMerge{}, LastActivity: now,
		Msgs: []fakeMsg{{ID: "1", AccountID: "signal", SortKey: 1, SenderID: "@peer:example.test", Timestamp: now, Text: "container"}},
	}
	f.addChat(parent)
	// Only the last member qualifies. The first visit must not exhaust all
	// later visits on failed reads or rooms outside the account.
	for i := 0; i <= maxRosterRepairsPerRun; i++ {
		room := &fakeChat{
			ID: fmt.Sprintf("!room-%d:example.test", i), Type: "single", AccountID: "signal",
			MergedIntoChatID: parent.ID, SearchAccountID: "detail-only",
			Participants: []map[string]any{{"id": "@peer:example.test"}},
		}
		switch i {
		case 0:
			room.Type = "group"
		case 1:
			room.Merge = &ChatMerge{}
		case 2:
			room.MergedIntoChatID = "!elsewhere:example.test"
		case 3:
			f.setChatGetFailure(room.ID, true)
		default:
			if i < maxRosterRepairsPerRun {
				room.AccountID = "foreign"
			}
		}
		f.addChat(room)
		parent.Merge.ChatIDs = append(parent.Merge.ChatIDs, room.ID)
	}
	last := parent.Merge.ChatIDs[maxRosterRepairsPerRun]
	imp, st, closeServer := newTestImporter(t, f)
	t.Cleanup(closeServer)
	opts := ImportOptions{AccountID: "signal", NoMedia: true, Scheduled: true}
	sum, err := imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.EqualValues(t, 1, sum.MessagesAdded)
	ids, err := st.ListSourceConversationIDsContext(t.Context(), sum.SourceID)
	require.NoError(t, err)
	assert.Equal(t, []string{parent.ID}, ids)

	opts.ShouldStop = func() bool {
		return slices.ContainsFunc(f.requests(), func(req string) bool { return strings.HasPrefix(req, "/v1/chats/"+last+"?") })
	}
	sum, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	require.True(t, sum.Stopped)
	state, err := imp.loadResumeState(t.Context(), sum.SourceID, false)
	require.NoError(t, err)
	require.NotNil(t, state.Chats[last])
	assert.Equal(t, parent.ID, state.Chats[last].MemberOf)
	require.NotNil(t, state.Chats[last].RosterWork)
	assert.False(t, state.Chats[last].RosterWork.Verified)

	f.appendMsg(parent.ID, fakeMsg{ID: "2", AccountID: "signal", SortKey: 2, SenderID: "@peer:example.test", Timestamp: now.Add(time.Minute), Text: "next"})
	opts.ShouldStop = nil
	sum, err = imp.Import(t.Context(), opts)
	require.NoError(t, err)
	assert.EqualValues(t, 1, sum.MessagesAdded, "interrupted member work must yield to container messages")
	for range 2 {
		_, err = imp.Import(t.Context(), opts)
		require.NoError(t, err)
	}
	state, err = imp.loadResumeState(t.Context(), sum.SourceID, false)
	require.NoError(t, err)
	assert.True(t, state.Chats[last].RosterWork.Verified)
	assert.Len(t, state.Chats, maxRosterRepairsPerRun+2)
	assert.Len(t, queryStoredBeeperMessages(t, st), 2)
}

func TestMergedMemberFailedProbeBackoff(t *testing.T) {
	f := newFakeBeeper(t)
	parent := &fakeChat{ID: "!parent:example.test", AccountID: "beeper", MemberAccountIDs: []string{"work"}, Type: "single", Merge: &ChatMerge{ChatIDs: []string{"!foreign:example.test", "!failed:example.test"}}, LastActivity: time.Now().UTC()}
	f.addChat(parent)
	f.addChat(&fakeChat{ID: "!foreign:example.test", AccountID: "other", SearchAccountID: "detail-only", Type: "single", MergedIntoChatID: parent.ID})
	f.setChatGetFailure("!failed:example.test", true)
	imp, _, closeServer := newTestImporter(t, f)
	t.Cleanup(closeServer)
	opts := ImportOptions{AccountID: "work", NoMedia: true}
	for range 2 {
		_, err := imp.Import(t.Context(), opts)
		require.NoError(t, err)
	}
	for _, id := range parent.Merge.ChatIDs {
		count := 0
		for _, req := range f.requests() {
			if strings.HasPrefix(req, "/v1/chats/"+id+"?") {
				count++
			}
		}
		assert.Equal(t, 1, count, id)
	}
}

func TestMergedMemberBudgetPreservesVerifiedWork(t *testing.T) {
	f := newFakeBeeper(t)
	imp, _, closeServer := newTestImporter(t, f)
	t.Cleanup(closeServer)
	room := &ChatState{MemberOf: "!parent:example.test", Done: true, RosterWork: &rosterWork{Verified: true, Phase: "matching"}}
	stop, err := imp.repairQuietRoster(t.Context(), 0, 0, "!room:example.test", ImportOptions{AccountID: "work", StopAt: time.Now().Add(-time.Second)}, room, time.Now().UTC(), &ImportSummary{})
	require.NoError(t, err)
	assert.True(t, stop)
	assert.True(t, room.RosterWork.Verified)
	assert.Empty(t, room.RosterRetryAfter)
}

func TestMergedMemberReanchorWithoutState(t *testing.T) {
	f := newFakeBeeper(t)
	const room = "!room:example.test"
	const parent = "!parent:example.test"
	f.addChat(&fakeChat{ID: room, AccountID: "work", SearchAccountID: "detail-only", Type: "single", MergedIntoChatID: parent})
	imp, _, closeServer := newTestImporter(t, f)
	t.Cleanup(closeServer)
	report, err := imp.planChatReanchor(t.Context(), 0, "work", store.BeeperReanchorConversation{SourceConversationID: room}, nil, true, map[string]Chat{}, AnchorResolution{}, false, 1, 1)
	require.NoError(t, err)
	assert.Equal(t, ReanchorChatNoHistory, report.Status)
	assert.Equal(t, parent, report.chatState.MemberOf)
	assert.True(t, report.chatState.Done)
}
