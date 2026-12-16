package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
)

func resolveTargetFixture(t *testing.T, handler http.HandlerFunc) (messageSendFixture, []string, int64) {
	t.Helper()
	f := newMessageSendFixture(t, "direct_chat")
	point, err := f.store.AddPersonContactPointContext(t.Context(), f.person.ID, store.PersonContactPointInput{
		AddressKind: store.ContactAddressPhone, OriginalValue: "+1 (202) 555-0123",
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	f.adapter.config.Beeper.URL = server.URL
	args := []string{"message", "resolve-target", "--person-uid", f.person.VCardUID, "--network=whatsapp", "--json"}
	return f, args, point.Envelope.ID
}

func TestMessageResolveTargetSameName(t *testing.T) {
	f, args, pointID := resolveTargetFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/accounts/beeper-account":
			_, _ = io.WriteString(w, `{"accountID":"beeper-account","status":"connected","bridge":{"type":"whatsapp"}}`)
		case "GET /v1/accounts/beeper-account/contacts":
			assert.Equal(t, "+12025550123", r.URL.Query().Get("query"))
			_, _ = io.WriteString(w, `{"items":[{"id":"other","fullName":"Avery Example","phoneNumber":"+12025550124"},{"id":"peer","fullName":"Avery Example","phoneNumber":"0012025550123"}]}`)
		case "POST /v1/chats/start":
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err)
			assert.JSONEq(t, `{"accountID":"beeper-account","user":{"id":"peer"},"allowInvite":false}`, string(body))
			_, _ = io.WriteString(w, `{"id":"live-room","chatID":"stale-room"}`)
		case "GET /v1/chats/live-room":
			assert.Equal(t, "-1", r.URL.Query().Get("maxParticipantCount"))
			_, _ = io.WriteString(w, `{"id":"live-room","accountID":"beeper-account","type":"single","participants":{"total":2,"items":[{"id":"me","isSelf":true},{"id":"peer","phoneNumber":"+12025550123"}]}}`)
		default:
			assert.Fail(t, "unexpected provider request", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	var events []api.CLIRunEvent
	err := f.adapter.runCLICommandWithRunner(t.Context(), api.CLIRunRequest{Args: args}, func(event api.CLIRunEvent) error {
		events = append(events, event)
		return nil
	}, func(context.Context, []string, map[string]string, string, func(string, string) error) error {
		return errors.New("resolve-target has no in-process handler")
	})
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, cliStreamStdout, events[0].Type)
	var out map[string]any
	require.NoError(t, json.Unmarshal([]byte(events[0].Data), &out))
	assert.Equal(t, "resolved", out["status"])
	assert.Equal(t, "yes", out["start_requested"])
	assert.Equal(t, "live-room", out["chat_id"])
	assert.InDelta(t, float64(f.source.ID), out["source_id"], 0)
	assert.Equal(t, []any{
		map[string]any{"user_id": "other", "reason": "identifier_mismatch"},
		map[string]any{"user_id": "peer", "reason": "matched", "point_id": float64(pointID), "kind": "phone"},
	}, out["candidates"])
	assert.NotContains(t, events[0].Data, "12025550123")
	assert.NotContains(t, events[0].Data, "12025550124")
	assert.NotContains(t, events[0].Data, "Avery")
}

func TestMessageResolveTargetScope(t *testing.T) {
	var calls atomic.Int32
	f, args, _ := resolveTargetFixture(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/v1/accounts/beeper-account":
			_, _ = io.WriteString(w, `{"accountID":"beeper-account","status":"connected","bridge":{"type":"whatsapp"}}`)
		case "/v1/accounts/other-account":
			_, _ = io.WriteString(w, `{"accountID":"other-account","status":"connected","bridge":{"type":"whatsapp"}}`)
		default:
			assert.Fail(t, "unexpected provider request")
		}
	})
	ctx := t.Context()
	run := func(args []string, grant *agentgrant.Grant, emit func(api.CLIRunEvent) error) error {
		return f.adapter.runCLIMessageResolveTarget(ctx, api.CLIRunRequest{Args: args, Grant: grant}, emit)
	}
	require.EqualError(t, run(args, &agentgrant.Grant{}, nil), "not_permitted")
	policy := f.adapter.beeperDraftPolicy
	f.adapter.beeperDraftPolicy = nil
	require.EqualError(t, run(args, nil, nil), "draft_disabled")
	require.EqualError(t, run(append(args, "--account=beeper-account"), nil, nil), "draft_disabled")
	assert.Zero(t, calls.Load())
	f.adapter.beeperDraftPolicy = policy
	other, err := f.store.GetOrCreateSource("beeper", "other-account")
	require.NoError(t, err)
	require.EqualError(t, run([]string{"message", "resolve-target", "--person-uid=" + f.person.VCardUID, "--network=signal"}, nil, nil), "draft_disabled")
	f.adapter.beeperDraftPolicy = append(f.adapter.beeperDraftPolicy, config.GmailDraftSource{SourceID: other.ID, Enabled: true})
	var output string
	require.NoError(t, run(args, nil, func(event api.CLIRunEvent) error {
		output = event.Data
		return nil
	}))
	assert.JSONEq(t, fmt.Sprintf(`{"status":"account_ambiguous","person_uid":%q,"network":"whatsapp","start_requested":"no","candidates":[],"accounts":["beeper-account","other-account"]}`, f.person.VCardUID), output)
	require.EqualError(t, run([]string{"message", "resolve-target", "--person-uid=" + f.person.VCardUID, "--account=other-account", "--network=signal"}, nil, nil), "network_mismatch")
	t.Run("disconnected account", func(t *testing.T) {
		f, args, _ := resolveTargetFixture(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/v1/accounts/other-account":
				_, _ = io.WriteString(w, `{"accountID":"other-account","status":"disconnected","bridge":{"type":"signal"}}`)
			case "/v1/accounts/beeper-account":
				_, _ = io.WriteString(w, `{"accountID":"beeper-account","status":"connected","bridge":{"type":"whatsapp"}}`)
			case "/v1/accounts/beeper-account/contacts":
				_, _ = io.WriteString(w, `{"items":[]}`)
			default:
				assert.Fail(t, "unexpected request")
			}
		})
		other, err := f.store.GetOrCreateSource("beeper", "other-account")
		require.NoError(t, err)
		f.adapter.beeperDraftPolicy = append(f.adapter.beeperDraftPolicy, config.GmailDraftSource{SourceID: other.ID, Enabled: true})
		var output string
		require.NoError(t, f.adapter.runCLIMessageResolveTarget(t.Context(), api.CLIRunRequest{Args: args}, func(event api.CLIRunEvent) error { output = event.Data; return nil }))
		assert.Contains(t, output, `"status":"no_match"`)
		assert.Contains(t, output, `"candidates":[]`)
		args = []string{"message", "resolve-target", "--person-uid=" + f.person.VCardUID, "--network=signal", "--account=other-account", "--json"}
		err = f.adapter.runCLIMessageResolveTarget(t.Context(), api.CLIRunRequest{Args: args}, nil)
		require.EqualError(t, err, "provider_unavailable")
		var coded *api.CLIRunCodedError
		require.ErrorAs(t, err, &coded)
		assert.Contains(t, coded.Err.Error(), "account_not_connected")
	})
}

func TestMessageResolveTargetErrors(t *testing.T) {
	for _, tc := range []struct {
		path, code, start string
		status            int
		receipt           bool
	}{
		{"/v1/accounts/beeper-account", "provider_unavailable", "no", 400, false},
		{"/v1/accounts/beeper-account/contacts", "provider_unavailable", "no", 400, false},
		{"/v1/chats/start", "remote_unknown", "unknown", 500, true},
		{"/v1/chats/start", "provider_rejected", "no", 400, true},
		{"/v1/chats/live-room", "provider_unavailable", "yes", 400, true},
	} {
		t.Run(tc.code+tc.path, func(t *testing.T) {
			var starts atomic.Int32
			f, args, _ := resolveTargetFixture(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					starts.Add(1)
				}
				if r.URL.Path == tc.path {
					http.Error(w, "private-body "+r.URL.String()+" "+r.Header.Get("Authorization"), tc.status)
					return
				}
				switch r.URL.Path {
				case "/v1/accounts/beeper-account":
					_, _ = io.WriteString(w, `{"accountID":"beeper-account","status":"connected","bridge":{"type":"whatsapp"}}`)
				case "/v1/accounts/beeper-account/contacts":
					_, _ = io.WriteString(w, `{"items":[{"id":"peer","phoneNumber":"+12025550123","email":"unrelated@example.test"}]}`)
				case "/v1/chats/start":
					_, _ = io.WriteString(w, `{"id":"live-room"}`)
				default:
					assert.Fail(t, "unexpected provider request")
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			var events []api.CLIRunEvent
			err := f.adapter.runCLIMessageResolveTarget(t.Context(), api.CLIRunRequest{Args: args}, func(event api.CLIRunEvent) error {
				events = append(events, event)
				return nil
			})
			require.EqualError(t, err, tc.code)
			var coded *api.CLIRunCodedError
			require.ErrorAs(t, err, &coded)
			for _, secret := range []string{"query=", "12025550123", "test-token", "private-body", "unrelated@example.test", f.adapter.config.Beeper.URL} {
				assert.NotContains(t, fmt.Sprint(coded.Err, events), secret)
			}
			if !tc.receipt {
				assert.Zero(t, starts.Load())
				assert.Empty(t, events)
				return
			}
			assert.Equal(t, int32(1), starts.Load())
			require.Len(t, events, 1)
			assert.Equal(t, cliStreamStderr, events[0].Type)
			var receipt resolveTargetOutput
			require.NoError(t, json.Unmarshal([]byte(events[0].Data), &receipt))
			assert.Equal(t, tc.start, receipt.StartRequested)
			assert.Empty(t, receipt.ChatID)
			require.Len(t, receipt.Candidates, 1)
			assert.Equal(t, "peer", receipt.Candidates[0].UserID)
		})
	}
}

func TestResolveTargetCommandArgs(t *testing.T) {
	const name = api.CLIRunMessageResolveTargetCommand
	assert.Contains(t, mcpDraftCommands(false), name)
	assert.NotContains(t, mcpDraftCommands(true), name)
	cmd := mcpDraftCommandConstructors[name]()
	require.NoError(t, cmd.ParseFlags([]string{"--person-uid=person", "--network", "whatsapp", "--account=work", "--json"}))
	args, err := daemonCLIArgsFromCobra(cmd, nil)
	require.NoError(t, err)
	require.True(t, api.IsCLIRunMessageResolveTarget(args))
	intent, err := parseResolveTargetArgs(append(args, "--verbose", "--log-level=debug"))
	require.NoError(t, err)
	assert.Equal(t, resolveTargetIntent{personUID: "person", network: "whatsapp", account: "work", json: true}, intent)
	for _, extra := range []string{"--account=other", "--network=signal", "--json=false", "--body=hi", "positional"} {
		_, err := parseResolveTargetArgs(append(args, extra))
		require.EqualError(t, err, "invalid_args")
	}
	for _, flags := range [][]string{{"--person-uid=person"}, {"--network=whatsapp"}, {"--person-uid=person", "--network=Whats App"}, {"--person-uid=person", "--network=signal", "--account="}} {
		_, err := parseResolveTargetArgs(append([]string{"message", "resolve-target"}, flags...))
		require.EqualError(t, err, "invalid_args")
	}
}
