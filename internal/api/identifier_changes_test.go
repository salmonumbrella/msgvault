package api

import (
	"bytes"
	"database/sql"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/identifiers"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/senderauth"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestIdentifierAuthenticatedInvoice(t *testing.T) {
	f := storetest.New(t)
	sender := f.EnsureParticipant("vendor@example.test", "Vendor", "example.test")
	invoice := func(n int64, account string) int64 {
		t.Helper()
		msg := f.NewMessage().WithSentAt(time.Unix(n, 0)).Build()
		msg.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		id, err := f.Store.UpsertMessage(msg)
		require.NoError(t, err)
		require.NoError(t, f.Store.UpsertMessageBody(id, sql.NullString{String: "Account: " + account, Valid: true}, sql.NullString{}))
		return id
	}
	previous := invoice(1, "001")
	id := invoice(2, "002")
	require.NoError(t, f.Store.UpsertMessageRaw(id, []byte("From: vendor@example.test\r\nAuthentication-Results: mx.example.test; spf=pass; dkim=pass; dmarc=pass header.from=example.test\r\n\r\n")))
	cfg := &config.Config{Data: config.DataConfig{DataDir: t.TempDir()}}
	cfg.SenderAuth.Sources = []config.SenderAuthSource{{SourceID: f.Source.ID, TrustedAuthservIDs: []string{"mx.example.test"}}}
	engine := query.NewEngine(f.Store.DB(), f.Store.IsPostgreSQL())
	t.Cleanup(func() { require.NoError(t, engine.Close()) })
	srv := NewServerWithOptions(ServerOptions{Config: cfg, Store: f.Store, Engine: engine, Logger: testLogger()})
	do := func(method, path string, body []byte, status int) []byte {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(body))
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		srv.Router().ServeHTTP(w, r)
		require.Equal(t, status, w.Code, w.Body.String())
		return w.Body.Bytes()
	}
	for _, bad := range []string{"message_id=41&message_id=42", "person_id=1&person_id=2&kind=phone", "message_id=1&kind=accounts", "person_id=1&kind=account&kind=phone", "message_id=1&person_id=2", "message_id=1&kind="} {
		do("GET", "/api/v1/identifiers?"+bad, nil, 400)
	}
	_, err := f.Store.DB().ExecContext(t.Context(), "UPDATE archive_metadata SET value='0' WHERE key='identifier_cursor'")
	require.NoError(t, err)
	for _, path := range []string{fmt.Sprintf("/api/v1/messages/%d", id), fmt.Sprintf("/api/v1/cli/message?id=%d", id)} {
		var got struct {
			Incomplete bool                 `json:"identifier_history_incomplete"`
			Auth       *senderauth.Verdict  `json:"sender_auth"`
			Changes    []identifiers.Change `json:"identifier_changes"`
		}
		require.NoError(t, json.Unmarshal(do(http.MethodGet, path, nil, 200), &got))
		assert.True(t, got.Incomplete)
		require.NotNil(t, got.Auth)
		assert.True(t, got.Auth.Verified)
		require.Len(t, got.Changes, 1)
		require.Len(t, got.Changes[0].Previous, 1)
		assert.Equal(t, previous, got.Changes[0].Previous[0].MessageID)
	}
	var history identifiers.History
	require.NoError(t, json.Unmarshal(do("GET", fmt.Sprintf("/api/v1/identifiers?message_id=%d", id), nil, 200), &history))
	require.Len(t, history.Pending, 1)
	body, err := json.Marshal(IdentifierReview{MessageID: id, Evidence: history.Pending[0].Evidence, Decision: "dismiss"})
	require.NoError(t, err)
	do("POST", "/api/v1/identifiers/review", body, 200)
	do("POST", "/api/v1/identifiers/review", body, 409)
}
