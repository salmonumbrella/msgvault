package zoomphone

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/persontiers"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

const owner = "owner@example.com"

func fakeClient(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &Client{endpoint: srv.URL + "/phone/users/me/call_history", http: srv.Client(), token: "fixture"}
}

func TestZoomPhoneHistory(t *testing.T) {
	st := storetest.New(t).Store
	now := time.Date(2026, 8, 31, 12, 0, 0, 0, time.UTC)
	var firstID, labelID int64
	for run := range 3 {
		var windows []string
		client := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method)
			assert.Equal(t, "/phone/users/me/call_history", r.URL.Path)
			params := r.URL.Query()
			assert.Equal(t, "100", params.Get("page_size"))
			from, to := params.Get("from"), params.Get("to")
			token := params.Get("next_page_token")
			windows = append(windows, from+" "+to+" "+token)
			if from[5:7] > "04" {
				_, _ = fmt.Fprint(w, `{"call_elements":[]}`)
				return
			}
			next := "more+/"
			if token != "" {
				next = ""
			}
			result, phone := "answered", "+12025550101"
			if run == 2 {
				result, phone = "no_answer", ""
			}
			_, _ = fmt.Fprintf(w, `{"next_page_token":%q,"call_elements":[{"call_element_id":%q,"direction":"inbound","start_time":%q,"caller_did_number":%q,"result":%q,"talk_time":150,"wait_time":70}]}`, next, from+token, from, phone, result)
		})
		summary, err := client.Import(t.Context(), st, owner, now)
		require.NoError(t, err)
		require.Len(t, windows, 8)
		assert.Equal(t, []string{
			"2026-03-01T00:00:00Z 2026-03-31T23:59:59Z ",
			"2026-03-01T00:00:00Z 2026-03-31T23:59:59Z more+/",
			"2026-04-01T00:00:00Z 2026-04-30T23:59:59Z ",
			"2026-04-01T00:00:00Z 2026-04-30T23:59:59Z more+/",
		}, windows[:4])
		assert.Equal(t, "2026-08-01T00:00:00Z 2026-08-31T12:00:00Z ", windows[7])
		if run == 0 {
			assert.Equal(t, 4, summary.New)
		} else {
			assert.Equal(t, 4, summary.Existing)
			assert.Zero(t, summary.New)
		}
		rows, err := st.SourceMessageMetadata(t.Context(), summary.SourceID)
		require.NoError(t, err)
		require.Len(t, rows, 4)
		first := rows["2026-03-01T00:00:00Z"].ID
		if run == 0 {
			firstID = first
			labelID, err = st.EnsureLabel(t.Context(), summary.SourceID, "keep", "Keep", "user")
			require.NoError(t, err)
			require.NoError(t, st.ReplaceMessageLabels(firstID, []int64{labelID}))
		} else {
			assert.Equal(t, firstID, first)
			labels, err := st.MessageLabelIDsContext(t.Context(), first)
			require.NoError(t, err)
			assert.Equal(t, []int64{labelID}, labels)
		}
		for _, row := range rows {
			msg, err := st.GetMessageContext(t.Context(), row.ID)
			require.NoError(t, err)
			body, raw, err := st.GetMessageBodyAndRawContext(t.Context(), row.ID)
			require.NoError(t, err)
			assert.Contains(t, string(raw), `"wait_time":70`)
			if run == 2 {
				assert.False(t, row.Metadata.Valid)
				assert.Empty(t, msg.FromPhone)
				assert.Contains(t, body, "no_answer")
				assert.Contains(t, body, "no talk time")
			} else {
				assert.Equal(t, store.CallConnectedMetadata(150), row.Metadata)
				assert.Equal(t, "+12025550101", msg.FromPhone)
			}
		}
	}
}

func TestZoomPhoneTalkTime(t *testing.T) {
	for _, tc := range []struct {
		result, reason, event string
		want                  int
	}{
		{"answered", "", "incoming", 125}, {"accepted", "", "warm_transfer_incoming", 125},
		{"picked_up", "", "", 125}, {"connected", "", "outgoing", 125},
		{"missed", "", "", 0}, {"voicemail", "", "", 0}, {"answered_by_other", "", "", 0},
		{"answered", "answered_by_other", "", 0}, {"answered", "", "monitor", 0},
		{"answered", "", "barge", 0}, {"answered", "", "conference_barge", 0}, {"answered", "", "takeover", 0},
		{"answered", "", "listen", 0}, {"answered", "", "whisper", 0},
	} {
		e := element{Result: tc.result, Reason: tc.reason, Event: tc.event, Talk: 125}
		assert.Equal(t, tc.want, e.seconds(), "%+v", tc)
	}
}

func TestZoomPhonePeopleAndTiers(t *testing.T) {
	st := storetest.New(t).Store
	src, err := st.GetOrCreateSource("zoom_phone", owner)
	require.NoError(t, err)
	require.NoError(t, st.AddAccountIdentity(src.ID, owner, "manual"))
	participant, err := st.EnsureParticipantByPhone(t.Context(), "+12025550101", "Ana", store.PhoneIdentifierType)
	require.NoError(t, err)
	_, err = st.EnsureParticipant("ana@example.com", "Ana", "example.com")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipant(participant)
	require.NoError(t, err)
	now := time.Now().UTC()
	var calls []string
	for i, peer := range []string{
		`"caller_did_number":"+12025550101","caller_email":"invalid"`,
		`"callee_did_number":"+12025550101"`,
		`"caller_did_number":"+12025550101"`,
		`"caller_did_number":"+12025550102"`,
		`"caller_did_number":"+12025550101","caller_email":"ANA@example.com"`,
		`"caller_did_number":"5550101"`,
		`"caller_did_number":"+12025550103","caller_email":"ANA@example.com"`,
		`"caller_did_number":"+12025550101","caller_email":"ANA@example.com"`,
		`"caller_did_number":"+12025550104","caller_email":"ANA@example.com"`,
	} {
		direction := "inbound"
		if i == 1 {
			direction = "outbound"
		}
		seconds := 120
		if i == 2 {
			seconds = 119
		}
		calls = append(calls, fmt.Sprintf(`{"call_element_id":"%d","direction":%q,"caller_name":"Ana","callee_name":"Ana",%s,"result":"answered","talk_time":%d,"start_time":%q}`, i, direction, peer, seconds, now.AddDate(0, 0, -1-i).Format(time.RFC3339)))
	}
	client := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("to") == now.Format(time.RFC3339) {
			_, _ = fmt.Fprintf(w, `{"call_elements":[%s]}`, strings.Join(calls, ","))
		} else {
			_, _ = fmt.Fprint(w, `{"total_records":0}`)
		}
	})
	projector, err := activity.NewProjector(st, activity.Options{Timezone: "UTC", BatchSize: 500, MaxDirectCounterparts: 25})
	require.NoError(t, err)
	for run := range 2 {
		summary, err := client.Import(t.Context(), st, owner, now)
		require.NoError(t, err)
		if run == 0 {
			require.Equal(t, 9, summary.New)
		} else {
			require.Equal(t, 9, summary.Existing)
		}
		_, err = projector.RunOnce(t.Context())
		require.NoError(t, err)
		explanation, err := st.ExplainPersonTierContext(t.Context(), person.ID, store.PersonTierOptions{Config: persontiers.DefaultConfig()})
		require.NoError(t, err)
		assert.Equal(t, 4, explanation.Signals.CallsLong)
	}
	rows, err := st.SourceMessageMetadata(t.Context(), src.ID)
	require.NoError(t, err)
	get := func(key string) *store.APIMessage {
		msg, err := st.GetMessageContext(t.Context(), rows[key].ID)
		require.NoError(t, err)
		return msg
	}
	ana := get("0")
	require.Equal(t, "+12025550101", ana.FromPhone)
	assert.Equal(t, "+12025550102", get("3").FromPhone)
	assert.Equal(t, ana.FromPhone, get("4").FromPhone)
	assert.Equal(t, ana.FromPhone, get("7").FromPhone)
	for _, id := range []string{"6", "8"} {
		assert.Equal(t, "ana@example.com", get(id).FromEmail)
	}
	assert.Empty(t, get("5").FromPhone)
	assert.Equal(t, owner, get("1").FromEmail)
}

func TestZoomPhoneFailedFirstPage(t *testing.T) {
	st := storetest.New(t).Store
	for _, body := range []string{`{}`, `{"total_records":1,"call_logs":[{}]}`, `{"call_elements":[42]}`, `{"call_elements":[],"total_records":1}`} {
		client := fakeClient(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprint(w, body)
		})
		summary, err := client.Import(t.Context(), st, owner, time.Now())
		require.Error(t, err, body)
		assert.Zero(t, summary.SourceID)
	}
	sources, err := st.ListSourcesContext(t.Context(), "zoom_phone")
	require.NoError(t, err)
	assert.Empty(t, sources)
}

func TestZoomPhoneEmptyFinalPage(t *testing.T) {
	for _, first := range []string{`[]`, `[{}]`} {
		st := storetest.New(t).Store
		client := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Query().Get("next_page_token") == "" {
				_, _ = fmt.Fprintf(w, `{"total_records":1,"call_elements":%s,"next_page_token":"last"}`, first)
			} else {
				_, _ = fmt.Fprint(w, `{"call_elements":[]}`)
			}
		})
		_, err := client.Import(t.Context(), st, owner, time.Now())
		if first == "[]" {
			require.ErrorContains(t, err, "no call elements")
		} else {
			require.NoError(t, err)
		}
	}
}

func TestZoomPhoneRateLimitAndStart(t *testing.T) {
	st := storetest.New(t).Store
	now := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	attempts := 0
	client := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts <= 2 {
			assert.Equal(t, "2026-02-10T12:00:00Z", r.URL.Query().Get("from"))
		}
		if attempts == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		_, _ = fmt.Fprint(w, `{"total_records":0}`)
	})
	_, err := client.Import(t.Context(), st, owner, now)
	require.NoError(t, err)
	assert.Equal(t, 8, attempts)
}

func TestZoomPhonePeerAliases(t *testing.T) {
	st := storetest.New(t).Store
	emailID, err := st.EnsureParticipant("bo@example.com", "Bo", "example.com")
	require.NoError(t, err)
	_, _, err = st.CreatePersonFromParticipant(emailID)
	require.NoError(t, err)
	phoneID, err := st.EnsureParticipantByPhone(t.Context(), "+12025550101", "", store.PhoneIdentifierType)
	require.NoError(t, err)
	require.NoError(t, st.SetParticipantIdentifier(emailID, "email", "alias@example.com"))
	require.NoError(t, st.SetParticipantIdentifier(phoneID, store.PhoneIdentifierType, "+12025550102"))
	now := time.Now().UTC().Truncate(time.Second)
	client := fakeClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("to") != now.Format(time.RFC3339) {
			_, _ = fmt.Fprint(w, `{"total_records":0}`)
			return
		}
		_, _ = fmt.Fprintf(w, `{"call_elements":[
			{"call_element_id":"both","direction":"inbound","start_time":%[1]q,"caller_did_number":"+12025550101","caller_email":"bo@example.com"},
			{"call_element_id":"email","direction":"inbound","start_time":%[1]q,"caller_email":"alias@example.com"},
			{"call_element_id":"phone","direction":"inbound","start_time":%[1]q,"caller_did_number":"+12025550102"}
		]}`, now.Format(time.RFC3339))
	})
	summary, err := client.Import(t.Context(), st, owner, now)
	require.NoError(t, err)
	rows, err := st.SourceMessageMetadata(t.Context(), summary.SourceID)
	require.NoError(t, err)
	get := func(key string) *store.APIMessage {
		t.Helper()
		msg, err := st.GetMessageContext(t.Context(), rows[key].ID)
		require.NoError(t, err)
		return msg
	}
	both := get("both")
	assert.Equal(t, "bo@example.com", both.FromEmail)
	assert.Contains(t, both.Subject, "+12025550101")
	assert.Equal(t, "bo@example.com", get("email").FromEmail)
	assert.Equal(t, "+12025550101", get("phone").FromPhone)
}
