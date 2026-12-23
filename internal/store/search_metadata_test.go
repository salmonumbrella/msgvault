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

func TestSearchParticipantSenderPrecedence(t *testing.T) {
	ctx := t.Context()
	f := storetest.New(t)
	id := f.NewMessage().Create(t, f.Store)
	from := f.EnsureParticipant("from@example.org", "From", "example.org")
	sender := f.EnsureParticipant("sender@example.org", "Sender", "example.org")
	require.NoError(t, f.Store.ReplaceMessageRecipientsContext(ctx, id, "from", []int64{from}, nil))
	fallback := f.NewMessage().Create(t, f.Store)
	noSender := f.NewMessage().Create(t, f.Store)
	to := f.EnsureParticipant("to@example.org", "", "example.org")
	cc := f.EnsureParticipant("cc@example.org", "", "example.org")
	bcc := f.EnsureParticipant("bcc@example.org", "", "example.org")
	peer, err := f.Store.EnsureParticipantByIdentifierContext(ctx, "discord", "peer", "")
	require.NoError(t, err)
	require.NoError(t, f.Store.ReplaceMessageRecipientsContext(ctx, id, "to", []int64{to}, nil))
	require.NoError(t, f.Store.ReplaceMessageRecipientsContext(ctx, id, "cc", []int64{cc}, nil))
	require.NoError(t, f.Store.ReplaceMessageRecipientsContext(ctx, id, "bcc", []int64{bcc}, nil))
	require.NoError(t, f.Store.ReplaceMessageRecipientsContext(ctx, noSender, "to", []int64{peer}, nil))
	_, err = f.Store.DB().ExecContext(ctx, f.Store.Rebind("UPDATE messages SET sender_id = ? WHERE id IN (?, ?)"), sender, id, fallback)
	require.NoError(t, err)
	ids := []int64{id, fallback, noSender}
	metadata, err := f.Store.GetSearchMetadata(ctx, ids, search.Parse("has:attachment"), true)
	require.NoError(t, err)
	assert.Equal(t, from, metadata[id].FromParticipantID)
	assert.Equal(t, sender, metadata[fallback].FromParticipantID)
	assert.Zero(t, metadata[noSender].FromParticipantID)
	assert.Equal(t, []store.ParticipantDisplay{{ParticipantID: to, Display: "to@example.org"}}, metadata[id].ToParticipants)
	assert.Equal(t, []store.ParticipantDisplay{{ParticipantID: cc, Display: "cc@example.org"}}, metadata[id].CcParticipants)
	assert.Equal(t, []store.ParticipantDisplay{{ParticipantID: bcc, Display: "bcc@example.org"}}, metadata[id].BccParticipants)
	assert.Equal(t, []store.ParticipantDisplay{{ParticipantID: peer}}, metadata[noSender].ToParticipants)
	summaries, err := f.Store.GetMessagesSummariesByIDsContext(ctx, []int64{id})
	require.NoError(t, err)
	require.Len(t, summaries, 1)
	assert.Equal(t, sender, summaries[0].FromParticipantID)
	assert.Equal(t, "sender@example.org", summaries[0].FromEmail)
}
