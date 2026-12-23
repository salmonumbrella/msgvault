package api

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

var paymentWire = store.PaymentInstructions{Method: "wire", Wire: &store.PaymentWire{
	Account: "SYNTH-ACCT-A", IBAN: "XX00-SYNTH", SwiftBIC: "SYNTH-BIC!",
}}

// newPaymentTestServer serves a store holding a person and an email from
// sender@example.test that payments can cite.
func newPaymentTestServer(t *testing.T) (*Server, *store.Store, *bytes.Buffer, *store.Person, int64) {
	t.Helper()
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("gmail", "owner@example.test")
	require.NoError(t, err)
	sender, err := st.EnsureParticipant("sender@example.test", "Synthetic Sender", "example.test")
	require.NoError(t, err)
	conversation, err := st.EnsureConversation(t.Context(), source.ID, "payment-thread", "Payment details")
	require.NoError(t, err)
	messageID, err := st.UpsertMessage(&store.Message{
		SourceID: source.ID, ConversationID: conversation, SourceMessageID: "payment-message", MessageType: "email",
		SenderID: sql.NullInt64{Int64: sender, Valid: true}, SentAt: sql.NullTime{Time: time.Now().UTC(), Valid: true},
	})
	require.NoError(t, err)
	person, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Synthetic Payee"})
	require.NoError(t, err)
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := NewServer(&config.Config{Server: config.ServerConfig{APIPort: 8080}}, st, nil, logger)
	srv.operationGate = NewSerialOperationGate()
	srv.router = srv.setupRouter()
	return srv, st, &logs, person, messageID
}

func servePayment(t *testing.T, srv *Server, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.Router().ServeHTTP(rec, req)
	return rec
}

func assertNoPaymentValues(t *testing.T, text, label string) {
	t.Helper()
	for _, sentinel := range []string{"SYNTH-ACCT-A", "XX00-SYNTH", "SYNTH-BIC!"} {
		assert.NotContains(t, text, sentinel, label)
	}
}

func TestPersonPaymentAPIOwnerRoundTripAndErrors(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	srv, _, logs, person, messageID := newPaymentTestServer(t)
	base := fmt.Sprintf("/api/v1/people/%d/payments", person.ID)

	body, err := json.Marshal(store.PersonPaymentInput{MessageID: messageID, Instructions: paymentWire})
	require.NoError(err)
	res := servePayment(t, srv, http.MethodPost, base, string(body))
	require.Equal(http.StatusCreated, res.Code, res.Body.String())
	var created store.PersonPaymentWriteResult
	require.NoError(json.Unmarshal(res.Body.Bytes(), &created))
	assertNoPaymentValues(t, res.Body.String(), "mutations return only the id")

	res = servePayment(t, srv, http.MethodGet, base, "")
	require.Equal(http.StatusOK, res.Code, res.Body.String())
	assert.Equal("no-store", res.Header().Get("Cache-Control"))
	var list store.PersonPaymentList
	require.NoError(json.Unmarshal(res.Body.Bytes(), &list))
	require.Len(list.Versions, 1)
	assert.Equal(created.ID, list.Versions[0].ID)
	assert.Equal(paymentWire, list.Versions[0].Instructions)

	versionPath := fmt.Sprintf("%s/%d", base, created.ID)
	require.Equal(http.StatusOK, servePayment(t, srv, http.MethodDelete, versionPath, "").Code)
	for name, tc := range map[string]struct {
		method, path, body string
		want               int
	}{
		"malformed body":  {http.MethodPost, base, `{"message_id":"SYNTH-ACCT-A","instructions":{"method":"wire"}}`, http.StatusBadRequest},
		"unknown member":  {http.MethodPost, base, `{"XX00-SYNTH":1}`, http.StatusBadRequest},
		"trailing value":  {http.MethodPost, base, string(body) + `{"iban":"XX00-SYNTH"}`, http.StatusBadRequest},
		"invalid method":  {http.MethodPost, base, `{"message_id":1,"instructions":{"method":"SYNTH-ACCT-A"}}`, http.StatusBadRequest},
		"unknown person":  {http.MethodGet, "/api/v1/people/999999/payments", "", http.StatusNotFound},
		"unknown version": {http.MethodDelete, base + "/999999", "", http.StatusConflict},
		"retired version": {http.MethodPut, versionPath, string(body), http.StatusConflict},
	} {
		res := servePayment(t, srv, tc.method, tc.path, tc.body)
		assert.Equal(tc.want, res.Code, name+": "+res.Body.String())
		assert.Equal("no-store", res.Header().Get("Cache-Control"), name)
		assertNoPaymentValues(t, res.Body.String(), name)
	}
	assertNoPaymentValues(t, logs.String(), "server logs")
}

func TestPersonPaymentListHeldWhileGateBusy(t *testing.T) { //nolint:paralleltest // swaps the package-level operationGateWaitLimit
	assert, require := assert.New(t), require.New(t)
	oldLimit := operationGateWaitLimit
	operationGateWaitLimit = 20 * time.Millisecond
	t.Cleanup(func() { operationGateWaitLimit = oldLimit })
	srv, st, _, person, messageID := newPaymentTestServer(t)
	_, err := st.WritePersonPaymentContext(t.Context(), person.ID, 0, &store.PersonPaymentInput{MessageID: messageID, Instructions: paymentWire})
	require.NoError(err)
	path := fmt.Sprintf("/api/v1/people/%d/payments", person.ID)
	receipts := func() int {
		var count int
		require.NoError(st.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM person_payment_reads`).Scan(&count))
		return count
	}
	refused := func(label string) {
		res := servePayment(t, srv, http.MethodGet, path, "")
		assert.Equal(http.StatusServiceUnavailable, res.Code, label+": "+res.Body.String())
		assert.Equal("no-store", res.Header().Get("Cache-Control"), label)
		assertNoPaymentValues(t, res.Body.String(), label)
		assert.Zero(receipts(), label+" writes no receipt")
	}

	token := beginBackupFreeze(t, srv)
	refused("backup freeze")
	srv.Router().ServeHTTP(httptest.NewRecorder(), endBackupFreeze(t, token))

	gate, ok := srv.operationGate.(*SerialOperationGate)
	require.True(ok)
	done, ok := gate.BeginLabeledWorkContext(t.Context(), "msgvault import-emlx")
	require.True(ok)
	refused("held gate")
	done()

	require.Equal(http.StatusOK, servePayment(t, srv, http.MethodGet, path, "").Code)
	assert.Equal(1, receipts())
}

func TestPersonPaymentAPIRefusesAgentTokens(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	srv, st, logs, person, messageID := newPaymentTestServer(t)
	versionID, err := st.WritePersonPaymentContext(t.Context(), person.ID, 0, &store.PersonPaymentInput{MessageID: messageID, Instructions: paymentWire})
	require.NoError(err)
	srv.agentGrants = agentgrant.NewRegistry()
	_, secret, _, err := srv.agentGrants.Issue("payment-agent", []agentgrant.Permission{agentgrant.PermissionMessageRead},
		[]agentgrant.SourceRef{{ID: 1, Type: "gmail", Identifier: "owner@example.test"}}, time.Time{})
	require.NoError(err)
	body, err := json.Marshal(store.PersonPaymentInput{MessageID: messageID, Instructions: paymentWire})
	require.NoError(err)
	// rows counts current versions, all versions and read receipts.
	rows := func() (counts [3]int) {
		require.NoError(st.DB().QueryRowContext(t.Context(), `SELECT
			(SELECT COUNT(*) FROM person_payment_versions WHERE retired_at IS NULL AND superseded_by IS NULL),
			(SELECT COUNT(*) FROM person_payment_versions),
			(SELECT COUNT(*) FROM person_payment_reads)`).Scan(&counts[0], &counts[1], &counts[2]))
		return counts
	}
	base := fmt.Sprintf("/api/v1/people/%d/payments", person.ID)
	versionPath := fmt.Sprintf("%s/%d", base, versionID)
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, base, ""},
		{http.MethodPost, base, string(body)},
		{http.MethodPut, versionPath, string(body)},
		{http.MethodDelete, versionPath, ""},
	} {
		label := tc.method + " " + tc.path
		req := httptest.NewRequestWithContext(t.Context(), tc.method, tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "192.0.2.2:4242"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set(apiprotocol.AgentTokenHeader, secret)
		rec := httptest.NewRecorder()
		srv.Router().ServeHTTP(rec, req)
		// Owner-only operations refuse every delegated credential before routing.
		assert.Equal(http.StatusUnauthorized, rec.Code, label+": "+rec.Body.String())
		assertNoPaymentValues(t, rec.Body.String(), label)
		assert.Equal([3]int{1, 1, 0}, rows(), label+" changes no payment row")
	}
	assertNoPaymentValues(t, logs.String(), "server logs")
}
