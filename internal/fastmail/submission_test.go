package fastmail

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	approvedRead = `{"methodResponses":[
 ["Identity/get",{"accountId":"A","list":[{"id":"I","email":"mask@example.test"}]},"identity"],
 ["Email/get",{"accountId":"A","list":[{
 "id":"E","blobId":"B","from":[{"email":"mask@example.test"}],
 "to":[{"email":"to@example.test"}],"cc":[{"email":"copy@example.test"}],
 "bcc":[{"email":"hidden@example.test"},{"email":"to@example.test"}]
 }]},"email"]
 ]}`
	createdTuple  = `["EmailSubmission/set",{"accountId":"A","created":{"send":{"id":"S"}}},"submit"]`
	rejectedTuple = `["error",{"type":"forbidden","description":"private"},"submit"]`
)

func approvedFixture() ApprovedEmail {
	return ApprovedEmail{
		AccountID: "A", IdentityID: "I", EmailID: "E", BlobID: "B", From: "mask@example.test",
		To: []string{"to@example.test"}, Cc: []string{"copy@example.test"}, Bcc: []string{"hidden@example.test", "to@example.test"},
	}
}

func writableSession(baseURL string) sessionResponse {
	readOnly := false
	return sessionResponse{
		APIURL: baseURL + "/jmap", Capabilities: capabilitySet(CoreCapability, MailCapability, SubmissionCapability),
		Accounts: map[string]sessionAccount{"A": {IsReadOnly: &readOnly, AccountCapabilities: capabilitySet(MailCapability, SubmissionCapability)}},
	}
}

func fixtureSubmitter(t *testing.T, session testSessionFactory, read string, write http.HandlerFunc) (*Submitter, *atomic.Int32) {
	t.Helper()
	writes := new(atomic.Int32)
	srv := newTestServer(t, session, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		if strings.Contains(string(body), "EmailSubmission/set") {
			writes.Add(1)
			r.Body = io.NopCloser(strings.NewReader(string(body)))
			write(w, r)
			return
		}
		assert.JSONEq(t, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],
 "methodCalls":[
 ["Identity/get",{"accountId":"A","ids":["I"],"properties":["id","email"]},"identity"],
 ["Email/get",{"accountId":"A","ids":["E"],"properties":["id","blobId","from","to","cc","bcc"]},"email"]
 ]}`, string(body))
		_, _ = io.WriteString(w, read)
	})
	s := NewSubmitter(testToken, srv.Client())
	s.client.sessionURL = srv.URL + "/session"
	return s, writes
}

func TestSubmitApprovedEmail(t *testing.T) {
	for _, tc := range []struct {
		name, rcpt string
		firstBlind string
	}{
		{"concrete alias and distinct recipients", `[{"email":"to@example.test"},{"email":"copy@example.test"},{"email":"hidden@example.test"}]`, ""},
		{"blind copies only with literal asterisk", `[{"email":"ops*alerts@example.test"},{"email":"to@example.test"}]`, "ops*alerts@example.test"},
		{"quoted blind recipient", `[{"email":"\"team ops\"@example.test"},{"email":"to@example.test"}]`, `"team ops"@example.test`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := approvedFixture()
			read := approvedRead
			if tc.firstBlind != "" {
				a.To = nil
				a.Cc = nil
				a.Bcc[0] = tc.firstBlind
				wire, err := json.Marshal(tc.firstBlind)
				require.NoError(t, err)
				read = strings.Replace(read, `"hidden@example.test"`, string(wire), 1)
				read = strings.Replace(read, `"to":[{"email":"to@example.test"}],"cc":[{"email":"copy@example.test"}]`, `"to":null,"cc":null`, 1)
			}
			s, writes := fixtureSubmitter(t, writableSession, read, func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				assert.NoError(t, err)
				assert.JSONEq(t, `{"using":["urn:ietf:params:jmap:core","urn:ietf:params:jmap:mail","urn:ietf:params:jmap:submission"],
 "methodCalls":[["EmailSubmission/set",{"accountId":"A","create":{"send":{
 "identityId":"I","emailId":"E","envelope":{"mailFrom":{"email":"mask@example.test"},"rcptTo":`+tc.rcpt+`}}}},"submit"]]}`, string(body))
				_, _ = io.WriteString(w, `{"methodResponses":[`+createdTuple+`]}`)
			})
			got, err := s.Submit(t.Context(), a)
			require.NoError(t, err)
			assert.Equal(t, SubmissionResult{EmailID: "E", SubmissionID: "S"}, got)
			assert.Equal(t, int32(1), writes.Load())
		})
	}
}

func TestBareAddressRejectsHeaderSyntax(t *testing.T) {
	for _, raw := range []string{
		`Team <"team ops"@example.test>`,
		`"Team" <team@example.test>`,
		`"team ops"@example.test (Team)`,
		`<team@example.test>`,
		`team@example.test (Team)`,
	} {
		assert.False(t, bareAddress(raw), raw)
	}
}

func TestSubmitPreflight(t *testing.T) {
	for _, tc := range []struct {
		name           string
		changeSession  func(sessionResponse)
		changeApproval func(*ApprovedEmail)
		old, new       string
	}{
		{name: "missing account", changeSession: func(s sessionResponse) { s.Accounts["other"] = s.Accounts["A"]; delete(s.Accounts, "A") }},
		{name: "read only", changeSession: func(s sessionResponse) { *s.Accounts["A"].IsReadOnly = true }},
		{name: "missing core", changeSession: func(s sessionResponse) { delete(s.Capabilities, CoreCapability) }},
		{name: "missing mail", changeSession: func(s sessionResponse) { delete(s.Capabilities, MailCapability) }},
		{name: "missing submission", changeSession: func(s sessionResponse) { delete(s.Capabilities, SubmissionCapability) }},
		{name: "account lacks mail", changeSession: func(s sessionResponse) { delete(s.Accounts["A"].AccountCapabilities, MailCapability) }},
		{name: "account lacks submission", changeSession: func(s sessionResponse) { delete(s.Accounts["A"].AccountCapabilities, SubmissionCapability) }},
		{name: "no recipients", changeApproval: func(a *ApprovedEmail) { a.To = nil; a.Cc = nil; a.Bcc = nil }},
		{name: "missing revision", changeApproval: func(a *ApprovedEmail) { a.BlobID = "" }},
		{name: "invalid recipient", changeApproval: func(a *ApprovedEmail) { a.Bcc = []string{"invalid"} }},
		{name: "wrong account", old: `"A"`, new: `"other"`},
		{name: "wrong call", old: `"identity"`, new: `"email"`},
		{name: "wrong identity", old: `"I"`, new: `"other"`},
		{name: "approved wildcard From", changeApproval: func(a *ApprovedEmail) { a.From = "*@example.test" }, old: "mask@example.test", new: "*@example.test"},
		{name: "wildcard", old: "mask@example.test", new: "*@example.test"},
		{name: "unapproved alias", old: "mask@example.test", new: "private@example.test"},
		{name: "wrong email", old: `"E"`, new: `"other"`},
		{name: "wrong blob", old: `"B"`, new: `"other"`},
		{name: "extra From", old: `"from":[{"email":"mask@example.test"}]`, new: `"from":[{"email":"mask@example.test"},{"email":"other@example.test"}]`},
		{name: "wrong To", old: "to@example.test", new: "private@example.test"},
		{name: "wrong Cc", old: "copy@example.test", new: "private@example.test"},
		{name: "wrong Bcc", old: "hidden@example.test", new: "private@example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := approvedFixture()
			if tc.changeApproval != nil {
				tc.changeApproval(&a)
			}
			session := func(base string) sessionResponse {
				if tc.changeApproval != nil {
					assert.Fail(t, "invalid approval reached session discovery")
				}
				s := writableSession(base)
				if tc.changeSession != nil {
					tc.changeSession(s)
				}
				return s
			}
			read := strings.Replace(approvedRead, tc.old, tc.new, 1)
			if a.From == "*@example.test" {
				read = strings.ReplaceAll(approvedRead, tc.old, tc.new)
			}
			s, writes := fixtureSubmitter(t, session, read, http.NotFound)
			got, err := s.Submit(t.Context(), a)
			require.Error(t, err)
			require.NotErrorIs(t, err, ErrSubmissionUnknown)
			require.NotErrorIs(t, err, ErrSubmissionRejected)
			assert.NotContains(t, err.Error(), "private")
			assert.Zero(t, got)
			assert.Zero(t, writes.Load())
		})
	}
}

// Make cancellation win even if the response arrives before net/http
// observes the canceled request. A detached request still gets the success.
type cancellationTransport struct{ http.RoundTripper }

func (tr cancellationTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := tr.RoundTripper.RoundTrip(r)
	if err == nil && r.Context().Err() != nil {
		_ = resp.Body.Close()
		return nil, r.Context().Err()
	}
	return resp, err
}

func TestSubmitOutcome(t *testing.T) {
	for _, tc := range []struct {
		name, tuples, suffix string
		rejected             bool
	}{
		{"method error", rejectedTuple, "", true},
		{"not created", `["EmailSubmission/set",{"accountId":"A","notCreated":{"send":{"type":"forbidden","description":"private"}}},"submit"]`, "", true},
		{"method error for another account", strings.Replace(rejectedTuple, `"type":`, `"accountId":"other","type":`, 1), "", false},
		{"method error for approved account", strings.Replace(rejectedTuple, `"type":`, `"accountId":"A","type":`, 1), "", true},
		{"partial failure", strings.Replace(rejectedTuple, "forbidden", "serverPartialFail", 1), "", false},
		{"wrong echoed email", strings.Replace(createdTuple, `"id":"S"`, `"id":"S","emailId":"other"`, 1), "", false},
		{"untyped error", `["error",{},"submit"]`, "", false},
		{"untyped failure", `["EmailSubmission/set",{"accountId":"A","notCreated":{"send":{}}},"submit"]`, "", false},
		{"extra response", rejectedTuple + "," + createdTuple, "", false},
		{"conflict", strings.Replace(createdTuple, `"created":`, `"notCreated":{"send":{"type":"private"}},"created":`, 1), "", false},
		{"extra update", strings.Replace(createdTuple, `"created":`, `"updated":{"other":null},"created":`, 1), "", false},
		{"no response", "", "", false},
		{"wrong account", strings.Replace(createdTuple, `"A"`, `"other"`, 1), "", false},
		{"wrong key", strings.Replace(createdTuple, "send", "other", 1), "", false},
		{"wrong call", strings.Replace(createdTuple, "submit", "other", 1), "", false},
		{"missing id", strings.Replace(createdTuple, `"S"`, `""`, 1), "", false},
		{"wrong method", strings.Replace(createdTuple, "EmailSubmission/set", "Email/set", 1), "", false},
		{"trailing garbage", createdTuple, "private", false},
		{"oversized", createdTuple, strings.Repeat(" ", maxResponseBytes), false},
		{"lost connection", "", "", false},
		{"canceled", createdTuple, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s, writes := fixtureSubmitter(t, writableSession, approvedRead, func(w http.ResponseWriter, r *http.Request) {
				switch tc.name {
				case "lost connection":
					panic(http.ErrAbortHandler)
				case "canceled":
					cancel()
				}
				_, _ = io.WriteString(w, `{"methodResponses":[`+tc.tuples+`]}`+tc.suffix)
			})
			if tc.name == "canceled" {
				client := s.client.httpClient
				client.Transport = cancellationTransport{client.Transport}
			}
			got, err := s.Submit(ctx, approvedFixture())
			want := ErrSubmissionUnknown
			if tc.rejected {
				want = ErrSubmissionRejected
			}
			require.ErrorIs(t, err, want)
			assert.NotContains(t, err.Error(), "private")
			assert.NotContains(t, err.Error(), testToken)
			assert.Zero(t, got)
			assert.Equal(t, int32(1), writes.Load())
		})
	}
}

func TestSubmitCreatedID(t *testing.T) {
	for _, tc := range []struct {
		name, id string
		valid    bool
	}{
		{"embedded space", "S 1", false},
		{"punctuation", "S.1", false},
		{"non ASCII", "Sé", false},
		{"too long", strings.Repeat("S", 256), false},
		{"maximum length", strings.Repeat("Az0_-", 51), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tuple := strings.Replace(createdTuple, `"S"`, `"`+tc.id+`"`, 1)
			s, writes := fixtureSubmitter(t, writableSession, approvedRead, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"methodResponses":[`+tuple+`]}`)
			})
			got, err := s.Submit(t.Context(), approvedFixture())
			assert.Equal(t, int32(1), writes.Load())
			if tc.valid {
				require.NoError(t, err)
				assert.Equal(t, SubmissionResult{EmailID: "E", SubmissionID: tc.id}, got)
				return
			}
			require.ErrorIs(t, err, ErrSubmissionUnknown)
			assert.Zero(t, got)
		})
	}
}
