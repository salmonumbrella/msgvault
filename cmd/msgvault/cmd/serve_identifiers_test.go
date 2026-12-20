package cmd

import (
	"database/sql"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestIdentifierDraftPreviewAndRecheck(t *testing.T) {
	f := newDraftReplyFixture(t)
	a := f.grantedAdapter()
	sender, err := f.store.EnsureParticipant("sender@example.com", "Sender", "example.com")
	require.NoError(t, err)
	conv, err := f.store.EnsureConversation(t.Context(), f.source.ID, "earlier", "Invoice")
	require.NoError(t, err)
	_, err = f.store.PersistMessage(&store.MessagePersistData{
		Message:  &store.Message{SourceID: f.source.ID, ConversationID: conv, SourceMessageID: "INBOX|1", SenderID: sql.NullInt64{Int64: sender, Valid: true}, MessageType: "email", SentAt: sql.NullTime{Valid: true, Time: time.Unix(1, 0)}},
		BodyText: sql.NullString{String: "Account: 001", Valid: true},
	})
	require.NoError(t, err)
	require.NoError(t, f.store.UpsertMessageBody(f.parentID, sql.NullString{String: "Account: 002", Valid: true}, sql.NullString{}))
	args := []string{"draft-reply", strconv.FormatInt(f.parentID, 10), "--from", testutil.IMAPTestUsername, "--body", "Thanks.", "--json"}
	events, err := lintRun(t, a, nil, append(args, "--identifier-review=preview", "--validate-only")...)
	require.NoError(t, err)
	preview := lintObject(t, events)
	assert.Equal(t, true, preview["pending"])
	token, ok := preview["token"].(string)
	require.True(t, ok)
	require.NoError(t, f.store.UpsertMessageBody(f.parentID, sql.NullString{String: "Account: 003", Valid: true}, sql.NullString{}))
	_, err = lintRun(t, a, nil, append(args, "--identifier-review="+token)...)
	require.EqualError(t, err, "identifier_review_changed")
	assertDraftRows(t, f.store)
}
