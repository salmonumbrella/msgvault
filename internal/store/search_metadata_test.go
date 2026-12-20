package store_test

import (
	"bytes"
	"database/sql"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestSearchMetadataUsesIndexAndAttachments(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	f := storetest.New(t)
	id := f.NewMessage().WithSubject("Plan").WithSnippet("prefix without match").Create(t, f.Store)
	sender := f.EnsureParticipant("sender@example.com", "Sender", "example.com")
	require.NoError(f.Store.ReplaceMessageRecipients(id, "from", []int64{sender}, []string{"Sender"}))
	require.NoError(f.Store.UpsertFTS(id, "Plan", strings.Repeat("界", 300)+" needle context", "", "", ""))
	_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`INSERT INTO attachments(message_id,filename,mime_type,size,storage_path,content_hash) VALUES (?,'plan.pdf','application/pdf',10,'synthetic',NULL),(?,'budget.csv','text/csv',20,'synthetic',NULL)`), id, id)
	require.NoError(err)
	// A third attachment the sync hasn't written yet: the stored count wins over the row count.
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`UPDATE messages SET attachment_count = 3 WHERE id = ?`), id)
	require.NoError(err)
	emptyID := f.NewMessage().WithSubject("Empty").Create(t, f.Store)
	metadata, err := f.Store.GetSearchMetadata(t.Context(), []int64{id, emptyID, -1}, search.Parse("needle"), store.SearchMetadataOptions{IncludeSnippet: true, IncludeParticipants: true})
	require.NoError(err)
	require.Len(metadata[id].Participants, 1)
	assert.Equal(sender, metadata[id].Participants[0].ParticipantID)
	assert.NotContains(metadata, int64(-1))
	require.Contains(metadata, emptyID)
	assert.Equal([]string{}, metadata[emptyID].AttachmentNames)
	assert.Zero(metadata[emptyID].AttachmentCount)
	assert.Equal([]string{"plan.pdf", "budget.csv"}, metadata[id].AttachmentNames)
	assert.Equal(3, metadata[id].AttachmentCount)
	if !f.Store.IsPostgreSQL() {
		assert.Contains(metadata[id].MatchSnippet, "needle")
		assert.True(utf8.ValidString(metadata[id].MatchSnippet))
		assert.LessOrEqual(utf8.RuneCountInString(metadata[id].MatchSnippet), 162)
	} else {
		assert.Empty(metadata[id].MatchSnippet)
	}
	if !f.Store.IsPostgreSQL() {
		exec := searchMetadataExec(t, f.Store)
		exec("ALTER TABLE participant_contact_observations RENAME TO unavailable_observations")
		partial, err := f.Store.GetSearchMetadata(t.Context(), []int64{id}, nil, store.SearchMetadataOptions{IncludeParticipants: true})
		require.ErrorContains(err, "search participants")
		assert.Equal(metadata[id].AttachmentNames, partial[id].AttachmentNames)
		assert.Equal(3, partial[id].AttachmentCount)
		restricted, err := f.Store.GetSearchMetadata(t.Context(), []int64{id}, search.Parse("needle"), store.SearchMetadataOptions{IncludeSnippet: true})
		require.NoError(err)
		assert.Equal(metadata[id].AttachmentNames, restricted[id].AttachmentNames)
		assert.Contains(restricted[id].MatchSnippet, "needle")
		assert.Empty(restricted[id].Participants)
		exec("ALTER TABLE unavailable_observations RENAME TO participant_contact_observations")

		_, err = f.Store.DB().ExecContext(t.Context(), `DROP TABLE messages_fts`)
		require.NoError(err)
		var logs bytes.Buffer
		previousLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(previousLogger) })
		metadata, err = f.Store.GetSearchMetadata(t.Context(), []int64{id}, search.Parse("needle"), store.SearchMetadataOptions{IncludeSnippet: true})
		require.NoError(err)
		assert.Equal([]string{"plan.pdf", "budget.csv"}, metadata[id].AttachmentNames)
		assert.Equal(3, metadata[id].AttachmentCount)
		assert.Empty(metadata[id].MatchSnippet, "unavailable context falls back to the stored preview")
		assert.Contains(logs.String(), `level=WARN msg="sql error"`)
		assert.Contains(logs.String(), "no such table: messages_fts")
	}
}

func TestSearchMetadataSkipsUnnamedAttachments(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f := storetest.New(t)
	id := f.NewMessage().Create(t, f.Store)
	_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`INSERT INTO attachments(message_id,filename,mime_type,size,storage_path) VALUES (?,NULL,'application/octet-stream',10,'synthetic'),(?,'','application/octet-stream',10,'synthetic')`), id, id)
	require.NoError(err)
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`UPDATE messages SET attachment_count = 2 WHERE id = ?`), id)
	require.NoError(err)
	metadata, err := f.Store.GetSearchMetadata(t.Context(), []int64{id}, nil, store.SearchMetadataOptions{IncludeParticipants: true})
	require.NoError(err)
	assert.Equal([]string{}, metadata[id].AttachmentNames)
	assert.Equal(2, metadata[id].AttachmentCount)
}

func TestSearchMetadataORExcerpts(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)
	f := storetest.New(t)
	if f.Store.IsPostgreSQL() {
		t.Skip("match excerpts use SQLite FTS5")
	}
	var ids []int64
	for _, fixture := range []struct{ subject, body string }{
		{"First", "alpha beta evidence"},
		{"Second", "gamma delta evidence"},
		{"Partial", "alpha unrelated"},
		{"Prefix", "projection meeting evidence"},
	} {
		id := f.NewMessage().WithSubject(fixture.subject).WithSnippet("stored preview").Create(t, f.Store)
		require.NoError(f.Store.UpsertFTS(id, fixture.subject, strings.Repeat("padding ", 50)+fixture.body, "", "", ""))
		ids = append(ids, id)
	}
	q := search.ParseOR("alpha beta | gamma delta | subject:Partial | project meeting")
	messages, total, err := f.Store.SearchMessagesQueryContext(t.Context(), q, 0, 10)
	require.NoError(err)
	require.EqualValues(4, total)
	require.Len(messages, 4)
	metadata, err := f.Store.GetSearchMetadata(t.Context(), ids, q, store.SearchMetadataOptions{IncludeSnippet: true})
	require.NoError(err)
	assert.Contains(metadata[ids[0]].MatchSnippet, "alpha beta")
	assert.Contains(metadata[ids[1]].MatchSnippet, "gamma delta")
	assert.Empty(metadata[ids[2]].MatchSnippet, "matching one term of a conjunction is not a text match")
	assert.Contains(metadata[ids[3]].MatchSnippet, "projection meeting")
}

func searchMetadataExec(t *testing.T, st *store.Store) func(string, ...any) {
	t.Helper()
	return func(sql string, args ...any) {
		t.Helper()
		_, err := st.DB().ExecContext(t.Context(), st.Rebind(sql), args...)
		require.NoError(t, err)
	}
}

func TestSearchMetadataParticipantPage(t *testing.T) {
	f := storetest.New(t)
	chat := f.NewMessage().Create(t, f.Store)
	mail := f.NewMessage().Create(t, f.Store)
	other := f.NewMessage().Create(t, f.Store)
	alex := f.EnsureParticipant("alex@example.com", "Alex", "example.com")
	sam := f.EnsureParticipant("sam@example.com", "Sam", "example.com")
	lee := f.EnsureParticipant("lee@example.com", "Lee", "example.com")
	exec := searchMetadataExec(t, f.Store)
	exec("UPDATE participants SET email_address=NULL WHERE id=?", alex)
	exec("UPDATE messages SET message_type='signal' WHERE id=?", chat)
	exec("UPDATE messages SET sender_id=? WHERE id IN (?,?,?)", alex, chat, mail, other)
	require.NoError(t, f.Store.ReplaceMessageRecipients(mail, "from", []int64{sam}, []string{"Envelope"}))
	require.NoError(t, f.Store.ReplaceMessageRecipients(mail, "to", []int64{lee, alex}, []string{"Sam", "Sam"}))
	require.NoError(t, f.Store.ReplaceMessageRecipients(mail, "cc", []int64{alex}, []string{"Alex"}))
	require.NoError(t, f.Store.ReplaceMessageRecipients(mail, "bcc", []int64{lee}, []string{"Lee"}))
	page, err := f.Store.GetSearchMetadata(t.Context(), []int64{mail, chat}, nil, store.SearchMetadataOptions{IncludeParticipants: true})
	require.NoError(t, err)
	assert.NotContains(t, page, other)
	assert.Equal(t, []store.SearchParticipant{{Role: "from", ParticipantID: alex, Name: "Alex"}}, page[chat].Participants)
	assert.Equal(t, []store.SearchParticipant{
		{Role: "from", ParticipantID: sam, Name: "Envelope", Email: "sam@example.com"},
		{Role: "to", ParticipantID: lee, Name: "Sam", Email: "lee@example.com"},
		{Role: "to", ParticipantID: alex, Name: "Sam"},
		{Role: "cc", ParticipantID: alex, Name: "Alex"},
		{Role: "bcc", ParticipantID: lee, Name: "Lee", Email: "lee@example.com"},
	}, page[mail].Participants)
}

func TestSearchMetadataDirectChat(t *testing.T) {
	f := storetest.New(t)
	id := f.NewMessage().Create(t, f.Store)
	sender := f.EnsureParticipant("me@example.com", "Me", "example.com")
	peer := f.EnsureParticipant("peer@example.com", "Peer", "example.com")
	other := f.EnsureParticipant("other@example.com", "Peer", "example.com")
	exec := searchMetadataExec(t, f.Store)
	exec("UPDATE messages SET sender_id=?,message_type='beeper' WHERE id=?", sender, id)
	exec("UPDATE conversations SET conversation_type='direct_chat' WHERE id=?", f.ConvID)
	require.NoError(t, f.Store.EnsureConversationParticipant(f.ConvID, sender, "member"))
	require.NoError(t, f.Store.EnsureConversationParticipant(f.ConvID, peer, "member"))
	participants := func(q *search.Query) []store.SearchParticipant {
		t.Helper()
		page, err := f.Store.GetSearchMetadata(t.Context(), []int64{id}, q, store.SearchMetadataOptions{IncludeParticipants: true})
		require.NoError(t, err)
		return page[id].Participants
	}
	got := participants(nil)
	require.Len(t, got, 2)
	assert.Equal(t, "to", got[1].Role)
	assert.Equal(t, peer, got[1].ParticipantID)
	exec("UPDATE conversations SET conversation_type='group_chat' WHERE id=?", f.ConvID)
	group := participants(nil)
	require.Len(t, group, 1)
	assert.Equal(t, "from", group[0].Role)
	assert.Equal(t, sender, group[0].ParticipantID)
	exec("UPDATE conversations SET conversation_type='direct_chat' WHERE id=?", f.ConvID)
	exec("INSERT INTO conversation_policy(conversation_id,effective_tier) VALUES (?,'cold') ON CONFLICT(conversation_id) DO UPDATE SET effective_tier='cold'", f.ConvID)
	assert.Empty(t, participants(nil))
	assert.Empty(t, participants(&search.Query{}))
	cold := &search.Query{IncludeCold: true}
	assert.Equal(t, got, participants(cold))
	exec("UPDATE sources SET source_type='beeper' WHERE id=?", f.Source.ID)
	assert.Equal(t, []store.SearchParticipant{
		{Role: "from", ParticipantID: sender},
		{Role: "to", ParticipantID: peer},
	}, participants(cold), "cold visibility grants IDs without authorizing contact fields")
	require.NoError(t, f.Store.EnsureConversationParticipant(f.ConvID, other, "member"))
	assert.Equal(t, []store.SearchParticipant{{Role: "from", ParticipantID: sender}}, participants(cold))
	exec("UPDATE conversation_policy SET effective_tier='stub' WHERE conversation_id=?", f.ConvID)
	assert.Empty(t, participants(cold))
}

func TestSearchMetadataChatwootActivityHasNoInferredRecipient(t *testing.T) {
	f := storetest.New(t)
	st := f.Store
	src, err := st.GetOrCreateSource("chatwoot", "synthetic-inbox")
	require.NoError(t, err)
	agent := f.EnsureParticipant("agent@example.com", "Agent", "example.com")
	contact := f.EnsureParticipant("contact@example.com", "Contact", "example.com")
	engine := query.NewEngine(st.DB(), st.IsPostgreSQL())
	for _, key := range []string{"activity", "reply"} {
		recipients := []store.RecipientSet{{Type: "from", ParticipantIDs: []int64{agent}}}
		if key == "reply" {
			recipients = append(recipients, store.RecipientSet{Type: "to", ParticipantIDs: []int64{contact}})
		}
		id, err := st.PersistMessageContext(t.Context(), &store.MessagePersistData{
			Message: &store.Message{
				SourceID: src.ID, SourceMessageID: key, MessageType: "chatwoot",
				SenderID: sql.NullInt64{Int64: agent, Valid: true},
			},
			Conversation: &store.ConversationPersistData{
				SourceConversationID: "thread", ConversationType: "direct_chat",
				Participants: []store.ConversationParticipantRef{
					{ParticipantID: agent, Role: "member"},
					{ParticipantID: contact, Role: "member"},
				},
			},
			Recipients: recipients,
		})
		require.NoError(t, err)
		page, err := st.GetSearchMetadata(t.Context(), []int64{id}, nil, store.SearchMetadataOptions{IncludeParticipants: true})
		require.NoError(t, err)
		msg, err := engine.GetMessage(t.Context(), id)
		require.NoError(t, err)
		require.NotNil(t, msg)
		roles := page[id].Participants
		require.NotEmpty(t, roles)
		assert.Equal(t, "from", roles[0].Role)
		if key == "activity" {
			assert.Len(t, roles, 1)
			assert.Empty(t, msg.To)
			continue
		}
		require.Len(t, roles, 2)
		assert.Equal(t, "to", roles[1].Role)
		assert.Equal(t, contact, roles[1].ParticipantID)
		require.Len(t, msg.To, 1)
		assert.Equal(t, contact, msg.To[0].ParticipantID)
	}
}
