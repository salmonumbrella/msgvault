package profilecmd

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPersonReminderAddPrintsDate(t *testing.T) {
	const item = `{"id":1,"title":"Send the deck","person_id":7,"person_name":"Alex Example","due_date":"2026-10-20","effective_date":"2026-10-20"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/people/7/reminders":
			var body map[string]string
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, map[string]string{"text": "Send the deck next Tuesday"}, body)
			w.WriteHeader(http.StatusCreated)
		case "GET /api/v1/reminders":
			_, _ = w.Write([]byte(`{"reminders":[
					{"id":1,"person_id":7,"effective_date":"2026-10-20","title":"Call"},
					{"id":2,"person_id":77,"person_name":"Alex Example","effective_date":"2026-10-20","title":"Lunch"},
					{"id":3,"person_id":88,"person_name":"Alex Example","effective_date":"2026-10-20","title":"Dinner"}
				]}`))
			return
		case "POST /api/v1/reminders/1/complete":
		default:
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(item))
	}))
	t.Cleanup(server.Close)
	run := func(args ...string) string {
		t.Helper()
		cmd := testRuntime(server.URL).Reminder()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		require.NoError(t, cmd.ExecuteContext(t.Context()), out.String())
		return out.String()
	}
	assert.Equal(t, "Reminder 1: Send the deck, due Tue 2026-10-20\n", run("add", "7", "--text", "Send the deck next Tuesday"))
	list := run("list")
	assert.Regexp(t, `2026-10-20\s+7\s+open\s+Call`, list)
	assert.Regexp(t, `2026-10-20\s+77\s+Alex Example\s+open\s+Lunch`, list)
	assert.Regexp(t, `2026-10-20\s+88\s+Alex Example\s+open\s+Dinner`, list)
	assert.Equal(t, "Completed reminder 1: Send the deck\n", run("done", "1"))

	santiago, err := time.LoadLocation("America/Santiago")
	require.NoError(t, err)
	for _, tc := range []struct {
		zone       string
		now        time.Time
		days, want string
	}{
		{"Pacific/Kiritimati", time.Date(2026, 10, 14, 23, 0, 0, 0, time.UTC), "0", "2026-10-15"},
		{"America/Santiago", time.Date(2026, 9, 5, 0, 30, 0, 0, santiago), "1", "2026-09-06"},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/settings":
					_, _ = fmt.Fprintf(w, `{"settings":[{"key":"activity.timezone","value":{"string":%q}}]}`, tc.zone)
				case "GET /api/v1/reminders":
					q := r.URL.Query()
					assert.Equal(t, tc.want, q.Get("due_on_or_before"))
					assert.Equal(t, "7", q.Get("person_id"))
					assert.Equal(t, "true", q.Get("include_completed"))
					_, _ = w.Write([]byte(`{"reminders":[]}`))
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			cmd := testRuntime(server.URL).reminder(func() time.Time { return tc.now })
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetArgs([]string{"list", "--person", "7", "--due-within-days", tc.days, "--all", "--json"})
			require.NoError(t, cmd.ExecuteContext(t.Context()))
			assert.JSONEq(t, `{"reminders":[]}`, out.String())
		})
	}
}

func TestPersonReminderInvalidFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "7"}, "--text is required"},
		{[]string{"list", "--person", "0"}, "--person must be positive"},
		{[]string{"list", "--due-within-days", "-1"}, "--due-within-days must be between 0 and 3660"},
		{[]string{"list", "--due-within-days", "3661"}, "--due-within-days must be between 0 and 3660"},
		{[]string{"done", "0"}, "reminder ID must be a positive integer"},
	} {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			cmd := testRuntime("").Reminder()
			cmd.SetArgs(tc.args)
			cmd.SilenceErrors = true
			require.ErrorContains(t, cmd.ExecuteContext(t.Context()), tc.want)
		})
	}
}
