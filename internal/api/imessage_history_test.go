package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/apiprotocol"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/imessageblob"
	"go.kenn.io/msgvault/internal/verification"
)

func TestIMessageHistoryDetail(t *testing.T) {
	st := testutil.NewTestStore(t)
	source, err := st.GetOrCreateSource("apple_messages", "reader@example.test")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "thread", "Synthetic")
	require.NoError(t, err)
	id, err := st.UpsertMessageContext(t.Context(), &store.Message{
		SourceID: source.ID, ConversationID: conv, SourceMessageID: "sample", MessageType: "imessage",
	})
	require.NoError(t, err)
	require.NoError(t, st.UpsertMessageBodyContext(t.Context(), id, sql.NullString{String: "current", Valid: true}, sql.NullString{}))
	summary := imessageblob.RevisionBlob(t, imessageblob.OriginalParts{
		"0": {"lo": 0, "le": 1}, "1": {"lo": 1, "le": 1}, "2": {"lo": 2, "le": 1}, "3": {"lo": 3, "le": 1},
	}, imessageblob.EditHistory{
		"0": {{"t": imessageblob.Streamtyped("Your verification code is 482913")}, {"t": imessageblob.AttributedBody("current")}},
		"1": {{"t": imessageblob.Streamtyped("withdrawn")}},
		"2": {{"t": imessageblob.Streamtyped("incomplete")}, {"t": []byte("broken")}, {"t": imessageblob.Streamtyped("partial")}},
		"3": {{"t": imessageblob.Streamtyped("another part")}},
	}, 1)
	raw, err := json.Marshal(map[string]any{"body": "current", "body_note": "Body unavailable in part", "message_summary_info": summary})
	require.NoError(t, err)
	require.NoError(t, st.UpsertMessageRawWithFormatContext(t.Context(), id, raw, "imessage_json"))
	home := t.TempDir()
	srv := NewServerWithOptions(ServerOptions{
		Config: &config.Config{HomeDir: home, Data: config.DataConfig{DataDir: home}, Server: config.ServerConfig{APIKey: "owner", AgentAccess: true}},
		Store:  st, Logger: testLogger(),
	})
	// Shutdown runs after cancellation of the test context.
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	grant := func(name string, src *store.Source, permissions ...agentgrant.Permission) string {
		t.Helper()
		_, token, _, err := srv.agentGrants.Issue(name, permissions, []agentgrant.SourceRef{
			{ID: src.ID, Type: src.SourceType, Identifier: src.Identifier},
		}, time.Time{})
		require.NoError(t, err)
		return token
	}
	token := grant("masked", source, agentgrant.PermissionMessageRead)
	other, err := st.GetOrCreateSource("test", "other@example.test")
	require.NoError(t, err)
	outside := grant("outside", other, agentgrant.PermissionMessageRead, agentgrant.PermissionVerificationRead)
	request := func(path, agent string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v1"+path, nil)
		if agent == "" {
			req.Header.Set("X-Api-Key", "owner")
		} else {
			req.Header.Set(apiprotocol.AgentTokenHeader, agent)
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, req)
		return w
	}
	engine := query.NewEngine(st.DB(), st.IsPostgreSQL())
	detail := fmt.Sprintf("/messages/%d", id)
	for _, tc := range []struct {
		name   string
		engine query.Engine
		path   string
	}{
		{"store", nil, detail},
		{"engine", engine, detail},
		{"cli", engine, fmt.Sprintf("/cli/message?id=%d", id)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv.SetAnalyticsEngine(tc.engine, AnalyticsModeSQL)
			w := request(tc.path, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var got map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
			require.Contains(t, got, "edit_history")
			assert.JSONEq(t, `[
				{"part":0,"versions":["Your verification code is 482913","current"]},
				{"part":2,"note":"Edit history could not be read."},
				{"part":3,"versions":["another part"]}
			]`, string(got["edit_history"]))
			assert.JSONEq(t, `"Body unavailable in part"`, string(got["body_note"]))
			w = request(tc.path, outside)
			require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
			assert.NotContains(t, w.Body.String(), "edit_history")
			assert.NotContains(t, w.Body.String(), "body_note")

			w = request(tc.path, token)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), verification.Masked)
			for _, hidden := range []string{"edit_history", "body_note", "482913", "current", "another part"} {
				assert.NotContains(t, w.Body.String(), hidden)
			}
		})
	}

	// A damaged part can hide the verification cue for a code in another part.
	summary = imessageblob.RevisionBlob(t, imessageblob.OriginalParts{"0": {"lo": 0, "le": 1}, "1": {"lo": 1, "le": 1}},
		imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("Your verification code")}, {"t": []byte("broken")}}, "1": {{"t": imessageblob.Streamtyped("482913")}}})
	raw, err = json.Marshal(map[string]any{"message_summary_info": summary})
	require.NoError(t, err)
	require.NoError(t, st.UpsertMessageRawWithFormatContext(t.Context(), id, raw, "imessage_json"))
	for _, engine := range []query.Engine{nil, query.NewEngine(st.DB(), st.IsPostgreSQL())} {
		srv.SetAnalyticsEngine(engine, AnalyticsModeSQL)
		w := request(detail, token)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), verification.Masked)
		assert.NotContains(t, w.Body.String(), "482913")
		w = request(detail, "")
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), "482913")
		assert.Contains(t, w.Body.String(), "could not be read")
	}

	// A body note is independently visible and subject to verification masking.
	require.NoError(t, st.UpsertMessageRawWithFormatContext(t.Context(), id, []byte(`{"body_note":"Your sign-in code is 598712","message_summary_info":"%"}`), "imessage_json"))
	w := request(detail, "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "598712")
	assert.NotContains(t, w.Body.String(), "edit_history")
	w = request(detail, token)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), verification.Masked)
	assert.NotContains(t, w.Body.String(), "598712")
}
