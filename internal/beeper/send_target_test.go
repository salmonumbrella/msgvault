package beeper

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
)

func targetTestClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return NewClient(server.URL, func(context.Context) (string, error) { return "fixture-token", nil }, 10000)
}

func targetPoint(id int64, kind store.ContactAddressKind, value string) store.PersonContactPoint {
	return store.PersonContactPoint{Envelope: store.ValueEnvelope{ID: id}, AddressKind: kind, OriginalValue: value}
}

func TestResolveSendTargetNoStart(t *testing.T) {
	const phone = "+12025550123"
	for _, tc := range []struct {
		name, point, items, status, reason string
	}{
		{"empty", phone, `[]`, "no_match", ""},
		{"local point", "2025550123", ``, "no_match", "identifier_mismatch"},
		{"local contact", phone, `[{"id":"a","phoneNumber":"2025550123"}]`, "no_match", "identifier_mismatch"},
		{"invalid", phone, `[{"id":"a","phoneNumber":"+12025550123ext"}]`, "no_match", "identifier_mismatch"},
		{"self flag", phone, `[{"id":"a","phoneNumber":"+12025550123","isSelf":true}]`, "no_match", "self"},
		{"own ID", phone, `[{"id":"me","phoneNumber":"+12025550123"}]`, "no_match", "self"},
		{"blocked", phone, `[{"id":"a","phoneNumber":"+12025550123","cannotMessage":true}]`, "no_match", "cannot_message"},
		{"conflicting hits rejected first", phone, `[{"id":"a","phoneNumber":"+12025550123","cannotMessage":true},{"id":"a","phoneNumber":"+12025550123"}]`, "no_match", "cannot_message"},
		{"conflicting hits matched first", phone, `[{"id":"a","phoneNumber":"+12025550123"},{"id":"a","phoneNumber":"+12025550123","cannotMessage":true}]`, "no_match", "cannot_message"},
		{"different phone", phone, `[{"id":"a","phoneNumber":"+12025550124"}]`, "no_match", "identifier_mismatch"},
		{"two matches", phone, `[{"id":"b","phoneNumber":"+12025550123"},{"id":"a","phoneNumber":"+12025550123"}]`, "ambiguous", "matched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var searches atomic.Int32
			client := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				searches.Add(1)
				assert.Equal(t, "GET /v1/accounts/acct/contacts", r.Method+" "+r.URL.Path)
				_, _ = fmt.Fprintf(w, `{"items":%s}`, tc.items)
			})
			out, err := client.ResolveSendTarget(t.Context(), &Account{AccountID: "acct", User: User{ID: "me"}}, []store.PersonContactPoint{targetPoint(1, store.ContactAddressPhone, tc.point)})
			require.NoError(t, err)
			if tc.point != phone {
				assert.Zero(t, searches.Load())
			}
			assert.Equal(t, tc.status, out.Status)
			assert.Equal(t, "no", out.StartRequested)
			assert.Empty(t, out.ChatID)
			if tc.reason != "" {
				require.NotEmpty(t, out.Candidates)
				assert.Equal(t, tc.reason, out.Candidates[0].Reason)
			}
			if tc.status == "ambiguous" {
				require.Len(t, out.Candidates, 2)
				assert.Equal(t, "a", out.Candidates[0].UserID)
				assert.Equal(t, "b", out.Candidates[1].UserID)
			}
		})
	}
	for _, secondID := range []string{"peer", "other"} {
		t.Run(secondID, func(t *testing.T) {
			var starts atomic.Int32
			client := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/accounts/acct/contacts":
					switch r.URL.Query().Get("query") {
					case "peer@example.test":
						_, _ = io.WriteString(w, `{"items":[{"id":"peer","email":"peer@example.test"}]}`)
					case "+12025550123":
						_, _ = fmt.Fprintf(w, `{"items":[{"id":%q,"phoneNumber":"+12025550123"}]}`, secondID)
					default:
						assert.Fail(t, "unexpected identifier")
					}
				case "/v1/chats/start":
					starts.Add(1)
					_, _ = io.WriteString(w, `{"id":"room"}`)
				case "/v1/chats/room":
					_, _ = io.WriteString(w, `{"id":"room","accountID":"acct","type":"single","participants":{"total":1,"items":[{"id":"peer","phoneNumber":"+12025550123"}]}}`)
				default:
					assert.Fail(t, "unexpected provider request")
				}
			})
			out, err := client.ResolveSendTarget(t.Context(), &Account{AccountID: "acct"}, []store.PersonContactPoint{
				targetPoint(1, store.ContactAddressEmail, "peer@example.test"), targetPoint(2, store.ContactAddressPhone, "+12025550123"),
			})
			require.NoError(t, err)
			if secondID == "peer" {
				assert.Equal(t, "resolved", out.Status)
				assert.Equal(t, int32(1), starts.Load())
				assert.Contains(t, out.Candidates, SendTargetCandidate{UserID: "peer", Reason: "matched", PointID: 2, Kind: store.ContactAddressPhone})
			} else {
				assert.Equal(t, "ambiguous", out.Status)
				assert.Zero(t, starts.Load())
			}
		})
	}
}

func TestResolveSendTargetVerifiesLiveChat(t *testing.T) {
	const peer = `{"id":"peer","email":"Avery@Example.test"}`
	const roster = `"participants":{"total":1,"items":[` + peer + `]}`
	const direct = `"id":"room","accountID":"acct","type":"single",`
	for _, tc := range []struct {
		name, chat, reason string
	}{
		{"verified", direct + `"participants":{"total":2,"items":[{"id":"me","isSelf":true},` + peer + `]}`, ""},
		{"other chat", `"id":"other","accountID":"acct","type":"single",` + roster, "provider_identity_mismatch"},
		{"other account", `"id":"room","accountID":"other","type":"single",` + roster, "provider_identity_mismatch"},
		{"group", `"id":"room","accountID":"acct","type":"group",` + roster, "chat_not_direct"},
		{"container", direct + `"merge":{},` + roster, "chat_merged"},
		{"merged member", direct + `"mergedIntoChatID":"elsewhere",` + roster, ""},
		{"more", direct + `"participants":{"hasMore":true,"total":1,"items":[` + peer + `]}`, "roster_incomplete"},
		{"incomplete", direct + `"participants":{"total":2,"items":[` + peer + `]}`, "roster_incomplete"},
		{"extra", direct + `"participants":{"total":2,"items":[` + peer + `,{"id":"extra"}]}`, "participant_mismatch"},
		{"stale user ID", direct + `"participants":{"total":1,"items":[{"id":"other","email":"avery@example.test"}]}`, "participant_mismatch"},
		{"self conflict", direct + `"participants":{"total":1,"items":[{"id":"peer","isSelf":true}]}`, "self"},
		{"absent point", direct + `"participants":{"total":1,"items":[{"id":"peer"}]}`, "identifier_mismatch"},
		{"changed point", direct + `"participants":{"total":1,"items":[{"id":"peer","email":"other@example.test"}]}`, "identifier_mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var searches, starts atomic.Int32
			client := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /v1/accounts/acct/contacts":
					searches.Add(1)
					assert.Equal(t, "avery@example.test", r.URL.Query().Get("query"))
					_, _ = io.WriteString(w, `{"items":[`+peer+`,`+peer+`]}`)
				case "POST /v1/chats/start":
					starts.Add(1)
					_, _ = io.WriteString(w, `{"id":"room"}`)
				case "GET /v1/chats/room":
					_, _ = io.WriteString(w, "{"+tc.chat+"}")
				default:
					assert.Fail(t, "unexpected provider request")
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			out, err := client.ResolveSendTarget(t.Context(), &Account{AccountID: "acct"}, []store.PersonContactPoint{
				targetPoint(1, store.ContactAddressEmail, "AVERY@example.test"), targetPoint(2, store.ContactAddressEmail, "avery@example.test"),
			})
			require.NoError(t, err)
			assert.Equal(t, int32(1), searches.Load())
			assert.Equal(t, int32(1), starts.Load())
			assert.Equal(t, "yes", out.StartRequested)
			assert.Equal(t, tc.reason, out.Reason)
			if tc.reason == "" {
				assert.Equal(t, "resolved", out.Status)
				assert.Equal(t, "room", out.ChatID)
			} else {
				assert.Equal(t, "chat_unverified", out.Status)
				assert.Empty(t, out.ChatID)
			}
		})
	}
}

func TestTargetSearchFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"missing", `{}`, 200}, {"null", `{"items":null}`, 200},
		{"oversized", `{"items":[{"id":"peer"}]}` + strings.Repeat(" ", 1<<20), 200},
		{"provider error", "private-body query=private@example.test fixture-token", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			_, err := client.SearchContacts(t.Context(), "acct", "private@example.test")
			require.EqualError(t, err, "contact search failed")
			for _, secret := range []string{"private-body", "query=", "private@example.test", "fixture-token", client.baseURL} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}

func TestTargetAccountProof(t *testing.T) {
	client := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"accountID":"acct","bridge":{"type":"whatsapp"},"status":"disconnected"}`)
	})
	_, network, err := client.ProveAccountNetwork(t.Context(), "acct")
	require.ErrorIs(t, err, ErrAccountNotConnected)
	assert.Equal(t, "whatsapp", network)
}

func TestTargetInternationalFormatting(t *testing.T) {
	for _, raw := range []string{"0 0 44 20 7946 0000", "(00) 44 20 7946 0000"} {
		value, reason := targetIdentifier(store.ContactAddressPhone, raw)
		assert.Equal(t, "+442079460000", value)
		assert.Empty(t, reason)
	}
}

func TestTargetStartRejections(t *testing.T) {
	for _, tc := range []struct {
		status  int
		receipt string
	}{{400, "no"}, {408, "unknown"}, {500, "unknown"}} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			var starts atomic.Int32
			client := targetTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, `{"items":[{"id":"peer","email":"peer@example.test"}]}`)
					return
				}
				starts.Add(1)
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, "private-body query=private@example.test fixture-token")
			})
			out, err := client.ResolveSendTarget(t.Context(), &Account{AccountID: "acct"}, []store.PersonContactPoint{targetPoint(1, store.ContactAddressEmail, "peer@example.test")})
			require.Error(t, err)
			assert.Equal(t, tc.receipt, out.StartRequested)
			assert.EqualValues(t, 1, starts.Load())
			var failure *WriteError
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, tc.status, failure.Status)
			for _, secret := range []string{"private-body", "query=", "private@example.test", "fixture-token", client.baseURL} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}
}
