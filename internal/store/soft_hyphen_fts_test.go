package store_test

import (
	"database/sql"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestSoftHyphenUpgrade(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	s := f.Store
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := s.DB().ExecContext(ctx, s.Rebind(q), args...)
		require.NoError(t, err)
	}
	id := f.CreateMessage("newsletter")
	const body = "orchard Kranken\u00adversicherung"
	require.NoError(t, s.UpsertMessageBodyContext(ctx, id, sql.NullString{String: body, Valid: true}, sql.NullString{}))
	if s.IsPostgreSQL() {
		legacy := func(id int64, text string) {
			exec("UPDATE messages SET search_fts=to_tsvector('simple', ?), indexing_version=3 WHERE id=?", text, id)
		}
		legacy(id, body)
		// An unaffected importer-only name would be lost in a full rebuild.
		unaffected := f.CreateMessage("unaffected")
		require.NoError(t, s.UpsertMessageRawWithFormatContext(ctx, unaffected, []byte(`{"senderName":"Finch"}`), "beeper_json"))
		legacy(unaffected, "Oriole")

		sender := f.CreateMessage("sender")
		require.NoError(t, s.UpsertMessageRawWithFormatContext(ctx, sender, []byte(`{"senderName":"Ro\u00adbin"}`), "beeper_json"))
		legacy(sender, "Ro\u00adbin")

		const invoice = "in\u00advoice"
		linked := addChatFTSMessage(f, "linkedin", "Piper", "Morgan", invoice)
		legacy(linked, "Piper Morgan "+invoice)
		named := addChatFTSMessage(f, "linkedin", "Ro\u00adbin", "", "hello")
		legacy(named, "Ro\u00adbin hello")

		recipient := f.CreateMessage("recipient")
		p := f.EnsureParticipant("reader@example.test", "Reader", "example.test")
		const address = "news\u00adletter@example.test"
		exec(`INSERT INTO message_recipients(message_id, participant_id, recipient_type, email_address)
			VALUES (?, ?, 'to', ?)`, recipient, p, address)
		legacy(recipient, address)

		audio := addBeeperAudio(t, s, f.Source.ID, f.ConvID, "voice", strings.Repeat("a", 64))
		exec(`INSERT INTO voice_transcripts(message_id, attachment_id, vault_uid, source_id,
			source_version_id, content_version_id, transcript_text)
			VALUES (?, ?, 'vault', 'source', 'version', 'content', ?)`, audio.messageID, audio.attachmentID, "Thurs\u00adday")
		legacy(audio.messageID, "Thurs\u00adday")
	} else {
		// Importers can supply a display name absent from the stored envelope.
		require.NoError(t, s.UpsertFTSContext(ctx, id, "", body, "Oriole", "", ""))
		exec("UPDATE messages_fts SET body=? WHERE rowid=?", body, id)
	}
	exec("DELETE FROM applied_migrations WHERE name='soft_hyphen_fts'")
	exec("UPDATE archive_metadata SET value='74' WHERE key='schema_version'")

	engine := query.NewEngine(s.DB(), s.IsPostgreSQL())
	check := func(term string, want int) {
		t.Helper()
		hits, err := engine.Search(ctx, &search.Query{TextTerms: []string{term}}, 10, 0)
		require.NoError(t, err)
		assert.Len(t, hits, want, term)
	}
	finish, err := s.PrepareSchemaForDaemonContext(ctx)
	require.NoError(t, err)
	bodies, ok := engine.(query.MessageBodySearcher)
	require.True(t, ok)
	result, err := bodies.SearchMessageBodies(ctx, &search.Query{TextTerms: []string{"orchard"}}, 10, 0)
	if assert.NoError(t, err) {
		assert.Len(t, result.Messages, 1)
	}
	check("Krankenversicherung", 0)
	require.NotNil(t, finish)
	require.NoError(t, finish(ctx))
	check("Krankenversicherung", 1)
	if s.IsPostgreSQL() {
		check("newsletter", 1)
		check("Thursday", 1)
		check("Piper", 1)
		check("Morgan", 1)
		check("invoice", 1)
		check("Robin", 2)
		check("Ro\u00adbin", 2)
	}
	check("Oriole", 1)
}
