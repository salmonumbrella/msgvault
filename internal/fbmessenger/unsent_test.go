package fbmessenger

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil"
)

const unsentAlice = `{"sender_name":"Alice","timestamp_ms":1600000000000,"is_unsent":true}`

func TestImportDYI_UnsentOnly(t *testing.T) {
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	writeMessengerFile(t, dir, messengerJSON(unsentAlice))
	assert.False(t, importFixture(t, st, root).HardErrors)
	assert.Zero(t, countMessages(t, st, ""))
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
	const alice = `{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"one"}`
	const second = `{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"two"}`
	const bob = `{"sender_name":"Bob","timestamp_ms":1600000000000,"content":"one"}`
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
	st := testutil.NewTestStore(t)
	root, dir := messengerThreadDir(t)
	writeMessengerFile(t, dir, messengerJSON(`{"sender_name":"Alice","timestamp_ms":1600000000000,"content":"original"}`))
	require.False(t, importFixture(t, st, root).HardErrors)
	usePositionalKeys(t, st)
	id := messageIDAt(t, st, "inbox/alice_TEST", 0)
	writeMessengerFile(t, dir, messengerJSON(`{"sender_name":"Bob","timestamp_ms":1600000000000,"content":"new"},`+unsentAlice))
	require.False(t, importFixture(t, st, root).HardErrors)
	body, err := st.GetMessageBodyText(t.Context(), id)
	require.NoError(t, err)
	assert.Equal(t, "original", body)
	assert.Equal(t, 1, countMessages(t, st, "snippet = 'original' AND deleted_from_source_at IS NOT NULL"))
	assert.Equal(t, 1, countMessages(t, st, "snippet = 'new' AND deleted_from_source_at IS NULL"))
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
