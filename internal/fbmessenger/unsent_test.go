package fbmessenger

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

const (
	unsentAlice = `{"sender_name":"Alice","timestamp_ms":1600000000000,"is_unsent":true}`
	alice       = `{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one"}`
	second      = `{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"two"}`
	bob         = `{"sender_name":"Bob","timestamp_ms":1600000000000,"content":"one"}`
)

func TestImportDYI_UnsentOnly(t *testing.T) {
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	writeMessengerFile(t, dir, messengerJSON(unsentAlice))
	assert.False(t, importFixture(t, st, root).HardErrors)
	assert.Zero(t, countMessages(t, st, ""))
	var conversations int
	require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM conversations").Scan(&conversations))
	assert.Equal(t, 1, conversations)
}

func TestImportDYI_UnsentReimport(t *testing.T) {
	for _, tc := range []struct {
		format, live, unsent string
	}{
		{
			"DYI",
			messengerJSON(`{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"original",
				"photos":[{"uri":"a.jpg"}],"reactions":[{"actor":"Bob","reaction":"x"}]}`),
			messengerJSON(unsentAlice),
		},
		{
			"E2EE",
			`{"participants":["Alice","Bob"],"messages":[{"senderName":"Alice","timestamp":1600000000000,
				"text":"original","media":[{"uri":"a.jpg"}],"reactions":[{"actor":"Bob","reaction":"x"}]}]}`,
			`{"participants":["Alice","Bob"],"messages":[{"senderName":"Alice","timestamp":1600000000000,
				"text":"original","isUnsent":true}]}`,
		},
	} {
		t.Run(tc.format, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root, dir := messengerThreadDir(t)
			path := filepath.Join(dir, "message_1.json")
			if tc.format == "E2EE" {
				path = filepath.Join(root, "alice_1.json")
			}
			require.NoError(t, os.WriteFile(path, []byte(tc.live), 0o644))
			require.False(t, importFixture(t, st, root).HardErrors)
			var id int64
			require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT id FROM messages").Scan(&id))

			require.NoError(t, os.WriteFile(path, []byte(tc.unsent), 0o644))
			var first sql.NullTime
			for i := range 2 {
				require.False(t, importFixture(t, st, root).HardErrors)
				assert.Equal(t, 1, countMessages(t, st, ""))
				var marked sql.NullTime
				var photo, reaction string
				err := st.DB().QueryRowContext(t.Context(), st.Rebind(`
					SELECT m.deleted_from_source_at, a.source_attachment_id, r.reaction_value
					FROM messages m JOIN attachments a ON a.message_id = m.id
					JOIN reactions r ON r.message_id = m.id WHERE m.id = ?`), id).Scan(&marked, &photo, &reaction)
				require.NoError(t, err)
				assert.Equal(t, "a.jpg", photo)
				assert.Equal(t, "x", reaction)
				body, err := st.GetMessageBodyText(t.Context(), id)
				require.NoError(t, err)
				assert.Equal(t, "original\n\n[reacted: x (Bob)]", body)
				require.True(t, marked.Valid, "archived message should be marked deleted from source")
				if i == 0 {
					first = marked
				} else {
					assert.Equal(t, first, marked)
				}
			}
		})
	}
}

func TestImportDYI_UnsentMatches(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		wantRows            int
		markedSender        string
	}{
		{"ambiguous", alice + "," + second, unsentAlice, 2, ""},
		{"live twin", alice, unsentAlice + "," + alice, 1, ""},
		{"no time", `{"sender_name":"Alice","content":"one"}`, `{"sender_name":"Alice","is_unsent":true}`, 1, ""},
		{"blank sender", `{"sender_name":" ","timestamp_ms":1,"content":"one"}`,
			`{"sender_name":" ","timestamp_ms":1,"is_unsent":true}`, 1, ""},
		{"same content", alice + "," + bob, unsentAlice + "," + bob, 2, "Alice"},
		{"new live sender", alice, unsentAlice + "," + bob, 2, "Alice"},
		{"different millisecond", alice, `{"sender_name":"Alice","timestamp_ms":1600000000001,"is_unsent":true}`, 1, ""},
		{"same slug", `{"sender_name":"José","timestamp_ms":1600000000000,"content":"one"},
			{"sender_name":"Jose","timestamp_ms":1600000000000,"content":"two"}`,
			`{"sender_name":"Jos\u00c3\u00a9","timestamp_ms":1600000000000,"is_unsent":true}`, 2, "José"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root, dir := messengerThreadDir(t)
			writeMessengerFile(t, dir, messengerJSON(tc.before))
			require.False(t, importFixture(t, st, root).HardErrors)
			writeMessengerFile(t, dir, messengerJSON(tc.after))
			require.False(t, importFixture(t, st, root).HardErrors)
			assert.Equal(t, tc.wantRows, countMessages(t, st, ""))
			if tc.markedSender == "" {
				assert.Zero(t, countMessages(t, st, "deleted_from_source_at IS NOT NULL"))
				return
			}
			require.Equal(t, 1, countMessages(t, st, "deleted_from_source_at IS NOT NULL"))
			var sender string
			require.NoError(t, st.DB().QueryRowContext(t.Context(), `
				SELECT mr.display_name FROM messages m JOIN message_recipients mr ON mr.message_id = m.id
				WHERE mr.recipient_type = 'from' AND m.deleted_from_source_at IS NOT NULL`).Scan(&sender))
			assert.Equal(t, tc.markedSender, sender)
		})
	}
}

func TestImportDYI_UnsentReservesPositionalKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stamp  int64
		marked bool
	}{
		{"possible HTML", 1600000000000, false},
		{"millisecond JSON", 1600000000001, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root, dir := messengerThreadDir(t)
			writeMessengerFile(t, dir, messengerJSON(fmt.Sprintf(`{"sender_name":"Alice","timestamp_ms":%d,"content":"original"}`, tc.stamp)))
			require.False(t, importFixture(t, st, root).HardErrors)
			usePositionalKeys(t, st)
			id := messageIDAt(t, st, "inbox/alice_TEST", 0)
			writeMessengerFile(t, dir, messengerJSON(fmt.Sprintf(
				`{"sender_name":"Bob","timestamp_ms":%d,"content":"new"},{"sender_name":"Alice","timestamp_ms":%d,"is_unsent":true}`, tc.stamp, tc.stamp)))
			require.False(t, importFixture(t, st, root).HardErrors)
			checkArchivedMessage(t, st, id, "Alice", "original", tc.marked)
			assert.Equal(t, 1, countMessages(t, st, "snippet = 'new' AND deleted_from_source_at IS NULL"))
		})
	}
}

func TestImportDYI_UnsentLeavesHTMLCopy(t *testing.T) {
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	html := `<html><body><div>Participants: Alice, Bob</div><div>Alice</div>
		<div>one</div><div>Sep 13, 2020, 12:26:40 PM</div></body></html>`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "message_1.html"), []byte(html), 0o644))
	opts := ImportOptions{Me: Address("Test User").Email, RootDir: root, Format: "both", AttachmentsDir: t.TempDir()}
	for _, record := range []string{`{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one"}`, unsentAlice} {
		writeMessengerFile(t, dir, messengerJSON(record))
		summary, err := ImportDYI(t.Context(), st, opts)
		require.NoError(t, err)
		require.False(t, summary.HardErrors)
		require.Equal(t, 2, countMessages(t, st, ""))
	}
	assert.Equal(t, 1, countMessages(t, st, "deleted_from_source_at IS NOT NULL"))
	assert.Equal(t, 1, countMessages(t, st, "source_message_id LIKE '%html_%' AND deleted_from_source_at IS NULL"))
}

func checkArchivedMessage(t *testing.T, st *store.Store, id int64, sender, body string, marked bool) {
	t.Helper()
	var name string
	var deleted sql.NullTime
	require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind(`
		SELECT mr.display_name, m.deleted_from_source_at FROM messages m
		JOIN message_recipients mr ON mr.message_id=m.id AND mr.recipient_type='from'
		WHERE m.id=?`), id).Scan(&name, &deleted))
	assert.Equal(t, sender, name)
	assert.Equal(t, marked, deleted.Valid)
	text, err := st.GetMessageBodyText(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, body, text)
}

func TestImportDYI_UnsentReplay(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		ambiguous           bool
	}{
		{"marker missing", alice, bob, false},
		{"ambiguous", alice + "," + second, unsentAlice + "," + bob, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root, dir := messengerThreadDir(t)
			run := func(messages string) {
				writeMessengerFile(t, dir, messengerJSON(messages))
				require.False(t, importFixture(t, st, root).HardErrors)
			}
			run(tc.before)
			id := messageIDAt(t, st, "inbox/alice_TEST", 0)
			var secondID int64
			if tc.ambiguous {
				secondID = messageIDAt(t, st, "inbox/alice_TEST", 1)
			} else {
				run(unsentAlice)
			}
			want := countMessages(t, st, "") + 1
			run(tc.after)
			require.Equal(t, want, countMessages(t, st, ""))
			bobID := messageIDAt(t, st, "inbox/alice_TEST", want-1)
			for _, messages := range []string{tc.after, tc.before, bob + "," + tc.before} {
				run(messages)
				assert.Equal(t, want, countMessages(t, st, ""))
				checkArchivedMessage(t, st, id, "Alice", "one", !tc.ambiguous)
				checkArchivedMessage(t, st, bobID, "Bob", "one", false)
				if tc.ambiguous {
					checkArchivedMessage(t, st, secondID, "Alice", "two", false)
				}
			}
		})
	}
}

func TestImportDYI_UnsentSurvivorReaction(t *testing.T) {
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	writeMessengerFile(t, dir, messengerJSON(`{"sender_name":"Bob","timestamp_ms":1600000000000,"content":"one"},
		{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one"}`))
	require.False(t, importFixture(t, st, root).HardErrors)
	bob := messageIDAt(t, st, "inbox/alice_TEST", 0)
	alice := messageIDAt(t, st, "inbox/alice_TEST", 1)
	writeMessengerFile(t, dir, messengerJSON(unsentAlice+`,{"sender_name":"Bob","timestamp_ms":1600000000000,
		"content":"one","reactions":[{"actor":"Alice","reaction":"x"}]}`))
	require.False(t, importFixture(t, st, root).HardErrors)
	checkArchivedMessage(t, st, bob, "Bob", "one\n\n[reacted: x (Alice)]", false)
	checkArchivedMessage(t, st, alice, "Alice", "one", true)
}

func TestImportDYI_UnsentBlankSnippet(t *testing.T) {
	for _, media := range []bool{false, true} {
		t.Run(fmt.Sprintf("media=%t", media), func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root, dir := messengerThreadDir(t)
			other := `{"sender_name":"Alice","timestamp_ms":1600000000000}`
			if media {
				other = `{"sender_name":"Alice","timestamp_ms":1600000000000,"photos":[{"uri":"a.jpg"}]}`
			}
			writeMessengerFile(t, dir, messengerJSON(other+`,{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one"}`))
			require.False(t, importFixture(t, st, root).HardErrors)
			_, err := st.DB().ExecContext(t.Context(), "UPDATE messages SET snippet=NULL WHERE attachment_count>0")
			require.NoError(t, err)
			writeMessengerFile(t, dir, messengerJSON(unsentAlice))
			require.False(t, importFixture(t, st, root).HardErrors)
			assert.Equal(t, 2, countMessages(t, st, ""))
			assert.Zero(t, countMessages(t, st, "snippet IS NULL AND deleted_from_source_at IS NOT NULL"))
			assert.Equal(t, !media, countMessages(t, st, "snippet='one' AND deleted_from_source_at IS NOT NULL") == 1)
		})
	}
}

func writeUnsentE2EEFixture(t *testing.T, dir, messages string) {
	t.Helper()
	data := `{"participants":["Alice","Bob"],"messages":[` + messages + `]}`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "alice_1.json"), []byte(data), 0o644))
}

func TestImportDYI_UnsentDuplicateConversation(t *testing.T) {
	st := testutil.NewTestStore(t)
	root := t.TempDir()
	writeUnsentE2EEFixture(t, root, `{"senderName":"Alice","timestamp":1001,"text":"one"}`)
	require.False(t, importFixture(t, st, root).HardErrors)
	id := messageIDAt(t, st, "e2ee_cutover/alice_1", 0)
	dir := filepath.Join(root, "messages")
	require.NoError(t, os.Mkdir(dir, 0o755))
	writeUnsentE2EEFixture(t, dir, `{"senderName":"Alice","timestamp":1001,"isUnsent":true}`)
	require.False(t, importFixture(t, st, root).HardErrors)
	checkArchivedMessage(t, st, id, "Alice", "one", false)
}

func TestImportDYI_UnsentE2EEPositions(t *testing.T) {
	const alice = `{"senderName":"Alice","timestamp":1001,"text":"one"}`
	const unsent = `{"senderName":"Alice","timestamp":1001,"isUnsent":true}`
	const bob = `{"senderName":"Bob","timestamp":2002,"text":"two"}`
	for _, tc := range []struct{ name, first string }{
		{"new unsend", alice},
		{"already unsent", unsent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root := t.TempDir()
			writeUnsentE2EEFixture(t, root, tc.first+","+bob)
			require.False(t, importFixture(t, st, root).HardErrors)
			usePositionalKeys(t, st)
			n := countMessages(t, st, "")
			id := messageIDAt(t, st, "e2ee_cutover/alice_1", n-1)
			writeUnsentE2EEFixture(t, root, unsent+","+bob)
			require.False(t, importFixture(t, st, root).HardErrors)
			assert.Equal(t, n, countMessages(t, st, ""))
			checkArchivedMessage(t, st, id, "Bob", "two", false)
			writeUnsentE2EEFixture(t, root, unsent+`,{"senderName":"Bob","timestamp":2002,"isUnsent":true}`)
			require.False(t, importFixture(t, st, root).HardErrors)
			checkArchivedMessage(t, st, id, "Bob", "two", true)
		})
	}
}

func TestImportDYI_UnsentLimit(t *testing.T) {
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	writeMessengerFile(t, dir, messengerJSON(`{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one"},
		{"sender_name":"Bob","timestamp_ms":1600000000001,"content":"two"}`))
	require.False(t, importFixture(t, st, root).HardErrors)
	writeMessengerFile(t, dir, messengerJSON(unsentAlice+`,{"sender_name":"Bob","timestamp_ms":1600000000001,"is_unsent":true},
		{"sender_name":"Bob","timestamp_ms":1600000000002,"content":"three"}`))
	opts := ImportOptions{Me: Address("Test User").Email, RootDir: root, Limit: 1, AttachmentsDir: t.TempDir()}
	for i := 1; i <= 2; i++ {
		summary, err := ImportDYI(t.Context(), st, opts)
		require.NoError(t, err)
		require.False(t, summary.HardErrors)
		assert.Equal(t, int64(1), summary.MessagesProcessed)
		assert.Zero(t, summary.MessagesAdded)
		assert.Equal(t, i, countMessages(t, st, "deleted_from_source_at IS NOT NULL"))
		assert.Equal(t, 2, countMessages(t, st, ""))
	}
	require.False(t, importFixture(t, st, root).HardErrors)
	assert.Equal(t, 3, countMessages(t, st, ""))
}

func TestImportDYI_UnsentLiveEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, live, body string
	}{
		{"senderless", `{"timestamp_ms":1600000000000,"content":"one"}`, "one"},
		{"reaction", `{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one","reactions":[{"actor":"Bob","reaction":"x"}]}`, "one\n\n[reacted: x (Bob)]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := testutil.NewTestStore(t)
			root, dir := messengerThreadDir(t)
			writeMessengerFile(t, dir, messengerJSON(alice))
			require.False(t, importFixture(t, st, root).HardErrors)
			id := messageIDAt(t, st, "inbox/alice_TEST", 0)
			writeMessengerFile(t, dir, messengerJSON(unsentAlice+","+tc.live))
			require.False(t, importFixture(t, st, root).HardErrors)
			assert.Equal(t, 1, countMessages(t, st, ""))
			checkArchivedMessage(t, st, id, "Alice", tc.body, false)
			if tc.name == "reaction" {
				var reaction string
				require.NoError(t, st.DB().QueryRowContext(t.Context(), st.Rebind("SELECT reaction_value FROM reactions WHERE message_id = ?"), id).Scan(&reaction))
				assert.Equal(t, "x", reaction)
			}
		})
	}
}

func TestImportDYI_UnsentReplayAfterGC(t *testing.T) {
	st := testutil.NewTestStore(t)
	if st.IsPostgreSQL() {
		t.Skip("GC is SQLite-only")
	}
	root, dir := messengerThreadDir(t)
	run := func(messages string) {
		writeMessengerFile(t, dir, messengerJSON(messages))
		require.False(t, importFixture(t, st, root).HardErrors)
	}
	run(alice + "," + bob)
	bobID := messageIDAt(t, st, "inbox/alice_TEST", 1)
	run(unsentAlice + "," + bob)
	for _, tc := range []struct {
		scope search.DeletionScope
		want  int64
	}{{search.DeletionScopeActive, 1}, {search.DeletionScopeDeleted, 1}, {search.DeletionScopeAny, 2}} {
		_, total, err := st.SearchMessagesQueryContext(t.Context(), &search.Query{TextTerms: []string{"one"}, DeletionScope: tc.scope}, 0, 10)
		require.NoError(t, err)
		assert.Equal(t, tc.want, total, "scope %s", tc.scope)
	}
	plan, err := st.PlanGCContext(t.Context(), store.GCFilter{})
	require.NoError(t, err)
	require.EqualValues(t, 1, plan.SourceDeleted)
	deleted, err := st.ExecuteGCContext(t.Context(), plan)
	require.NoError(t, err)
	require.EqualValues(t, 1, deleted)
	run(bob)
	require.Equal(t, 1, countMessages(t, st, ""))
	checkArchivedMessage(t, st, bobID, "Bob", "one", false)
	run(`{"sender_name":"Bob","timestamp_ms":1600000000000,"is_unsent":true}`)
	checkArchivedMessage(t, st, bobID, "Bob", "one", true)
}

func TestImportDYI_UnsentSenderlessPreservesNames(t *testing.T) {
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	run := func(messages string) {
		writeMessengerFile(t, dir, messengerJSON(messages))
		require.False(t, importFixture(t, st, root).HardErrors)
	}
	run(`{"sender_name":"José","timestamp_ms":1600000000000,"content":"one"},` +
		`{"sender_name":"Jose","timestamp_ms":1600000000001,"content":"two"}`)
	joseAccent := messageIDAt(t, st, "inbox/alice_TEST", 0)
	jose := messageIDAt(t, st, "inbox/alice_TEST", 1)
	run(`{"timestamp_ms":1600000000000,"content":"one"},` +
		`{"sender_name":"Jose","timestamp_ms":1600000000001,"content":"two"}`)
	checkArchivedMessage(t, st, joseAccent, "José", "one", false)
	checkArchivedMessage(t, st, jose, "Jose", "two", false)
	run(`{"sender_name":"Jose","timestamp_ms":1600000000001,"is_unsent":true}`)
	checkArchivedMessage(t, st, joseAccent, "José", "one", false)
	checkArchivedMessage(t, st, jose, "Jose", "two", true)
}
