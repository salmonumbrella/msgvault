package api

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestHandleCLIMessageParticipantIDs(t *testing.T) {
	t.Parallel()
	require := require.New(t)
	assert := assert.New(t)
	st := testutil.NewTestStore(t)
	engine := query.NewEngine(st.DB(), st.IsPostgreSQL())
	defer func() { _ = engine.Close() }()
	srv := NewServerWithOptions(ServerOptions{
		Config: &config.Config{Server: config.ServerConfig{APIPort: 8080}},
		Store:  st,
		Engine: engine,
		Logger: testLogger(),
	})

	src, err := st.GetOrCreateSource("gmail", "owner@example.test")
	require.NoError(err)
	convID, err := st.EnsureConversation(t.Context(), src.ID, "thread-1", "")
	require.NoError(err)
	messageID, err := st.PersistMessage(&store.MessagePersistData{
		Message: &store.Message{
			SourceID:        src.ID,
			ConversationID:  convID,
			SourceMessageID: "gmail-42",
			MessageType:     "email",
			Subject:         sql.NullString{String: "Hello", Valid: true},
			SentAt:          sql.NullTime{Time: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), Valid: true},
		},
	})
	require.NoError(err)

	for _, role := range []string{"from", "to", "cc", "bcc"} {
		id, err := st.EnsureParticipant(role+"@example.test", role+" person", "example.test")
		require.NoError(err)
		require.NoError(st.ReplaceMessageRecipients(messageID, role, []int64{id}, nil))
	}

	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1/cli/message?id=gmail-42", nil)
	w := httptest.NewRecorder()
	srv.Router().ServeHTTP(w, req)
	require.Equal(http.StatusOK, w.Code)

	var resp struct {
		From []cliMessageAddress `json:"from"`
		To   []cliMessageAddress `json:"to"`
		Cc   []cliMessageAddress `json:"cc"`
		Bcc  []cliMessageAddress `json:"bcc"`
	}
	require.NoError(json.NewDecoder(w.Body).Decode(&resp))
	for role, addresses := range map[string][]cliMessageAddress{
		"from": resp.From,
		"to":   resp.To,
		"cc":   resp.Cc,
		"bcc":  resp.Bcc,
	} {
		stored, err := st.GetMessageRecipientsContext(t.Context(), messageID, role)
		require.NoError(err, role)
		require.Len(stored, 1, role)
		require.Len(addresses, 1, role)
		assert.NotZero(stored[0].ParticipantID, role)
		assert.Equal(stored[0].EmailAddress, addresses[0].Email, role)
		assert.Equal(stored[0].ParticipantID, addresses[0].ParticipantID, role)
	}
}
