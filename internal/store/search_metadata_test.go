package store_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/search"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestSearchMetadataUsesIndexAndAttachments(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	f := storetest.New(t)
	id := f.NewMessage().WithSubject("Plan").WithSnippet("prefix without match").Create(t, f.Store)
	require.NoError(f.Store.UpsertFTS(id, "Plan", strings.Repeat("界", 300)+" needle context", "", "", ""))
	_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`INSERT INTO attachments(message_id,filename,mime_type,size,storage_path,content_hash) VALUES (?,'plan.pdf','application/pdf',10,'synthetic',NULL),(?,'budget.csv','text/csv',20,'synthetic',NULL)`), id, id)
	require.NoError(err)
	// A third attachment the sync hasn't written yet: the stored count wins over the row count.
	_, err = f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(`UPDATE messages SET attachment_count = 3 WHERE id = ?`), id)
	require.NoError(err)
	emptyID := f.NewMessage().WithSubject("Empty").Create(t, f.Store)
	metadata, err := f.Store.GetSearchMetadata(t.Context(), []int64{id, emptyID, -1}, search.Parse("needle"), true)
	require.NoError(err)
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
		_, err = f.Store.DB().ExecContext(t.Context(), `DROP TABLE messages_fts`)
		require.NoError(err)
		var logs bytes.Buffer
		previousLogger := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
		t.Cleanup(func() { slog.SetDefault(previousLogger) })
		metadata, err = f.Store.GetSearchMetadata(t.Context(), []int64{id}, search.Parse("needle"), true)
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
	metadata, err := f.Store.GetSearchMetadata(t.Context(), []int64{id}, nil, false)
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
	metadata, err := f.Store.GetSearchMetadata(t.Context(), ids, q, true)
	require.NoError(err)
	assert.Contains(metadata[ids[0]].MatchSnippet, "alpha beta")
	assert.Contains(metadata[ids[1]].MatchSnippet, "gamma delta")
	assert.Empty(metadata[ids[2]].MatchSnippet, "matching one term of a conjunction is not a text match")
	assert.Contains(metadata[ids[3]].MatchSnippet, "projection meeting")
}

func TestSearchMetadataParticipantPage(t *testing.T) {
	f := storetest.New(t)
	chat := f.NewMessage().Create(t, f.Store)
	mail := f.NewMessage().Create(t, f.Store)
	other := f.NewMessage().Create(t, f.Store)
	alex := f.EnsureParticipant("alex@example.com", "Alex", "example.com")
	sam := f.EnsureParticipant("sam@example.com", "Sam", "example.com")
	lee := f.EnsureParticipant("lee@example.com", "Lee", "example.com")
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := f.Store.DB().ExecContext(t.Context(), f.Store.Rebind(sql), args...)
		require.NoError(t, err)
	}
	exec("UPDATE participants SET email_address=NULL WHERE id=?", alex)
	exec("UPDATE messages SET message_type='signal' WHERE id=?", chat)
	exec("UPDATE messages SET sender_id=? WHERE id IN (?,?,?)", alex, chat, mail, other)
	exec(`INSERT INTO message_recipients(message_id,participant_id,recipient_type,display_name) VALUES
 (?,?,'from','Envelope'), (?,?,'to','Sam'), (?,?,'to','Sam'), (?,?,'cc','Alex'), (?,?,'bcc','Lee')`, mail, sam, mail, lee, mail, alex, mail, alex, mail, lee)
	page, err := f.Store.GetSearchMetadata(t.Context(), []int64{mail, chat}, nil, false)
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
