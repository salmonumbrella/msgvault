package cmd

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestMCPPersonReminders(t *testing.T) {
	f := storetest.NewOn(t, lendTestArchive(t))
	var createBody atomic.Value
	backend, ben := newPersonRecord(t, f, "ben@example.test", func(r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/reminders") && r.URL.Query().Get("dry_run") != "true" {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				assert.Fail(t, "read reminder request", "%v", err)
				return
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			createBody.Store(string(body))
		}
	})
	ada, _, err := f.Store.CreatePersonFromParticipantWithDisplayNameContext(t.Context(), f.EnsureParticipant("ada@example.test", "", "example.test"), new("Ada"))
	require.NoError(t, err)
	var approvals []string
	action := "accept"
	session := loopOperationMCPSession(t, backend, []mcpserver.OperationFamily{mcpserver.OperationFamilyRecords}, &sdkmcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *sdkmcp.ElicitRequest) (*sdkmcp.ElicitResult, error) {
		approvals = append(approvals, req.Params.Message)
		return &sdkmcp.ElicitResult{Action: action, Content: map[string]any{"confirm": action == "accept"}}, nil
	}})
	call := func(name string, args map[string]any) *sdkmcp.CallToolResult {
		t.Helper()
		result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
		require.NoError(t, err)
		return result
	}
	const date = "2026-10-15"
	text := fmt.Sprintf("Called @[Ada](person:%d) and @[Ben](person:%d) about the trail map", ada.ID, ben)
	note := map[string]any{"person_ids": []int64{ada.ID}, "date": date, "kind": "call", "text": "  " + text + "\n"}
	entry := loopToolOutput[generated.DailyNoteEntry](t, call("log_person_note", note))
	assert.Equal(t, text, entry.Body)
	assert.Equal(t, "mcp", entry.Author)
	assert.Equal(t, "call", string(entry.Kind))
	assert.ElementsMatch(t, []int64{ada.ID, ben}, entry.PersonIds)
	require.Len(t, approvals, 1)
	assert.JSONEq(t, fmt.Sprintf(`{"operation":"log_person_note","date":%q,"kind":"call","text":%q,"people":[{"person_id":%d,"name":"unnamed person"},{"person_id":%d,"name":"Ada"}]}`, date, text, ben, ada.ID), approvals[0])
	for _, id := range entry.PersonIds {
		result := loopToolOutput[map[string]any](t, call("timeline", map[string]any{"with": fmt.Sprintf("person:%d", id), "date": date}))
		assert.Contains(t, result["markdown"], "trail map")
	}
	delete(note, "kind")
	action = "decline"
	assert.True(t, call("log_person_note", note).IsError)
	action = "accept"
	require.Len(t, approvals, 2)
	assert.Contains(t, approvals[1], `"kind":"note"`)
	note["person_ids"] = []int64{ada.ID, 999999}
	assert.Equal(t, "not_found", loopToolFailure(t, call("log_person_note", note))["error"])
	assert.Len(t, approvals, 2)
	entries, err := f.Store.ListDailyNoteEntriesContext(t.Context(), date, 10, 0)
	require.NoError(t, err)
	assert.Len(t, entries, 1)

	before := len(approvals)
	for _, tc := range []struct {
		name, code string
		args       map[string]any
	}{
		{"log_person_note", "invalid_arguments", map[string]any{"person_ids": []int64{ben}, "date": "2026-02-30", "text": "Call"}},
		{"log_person_note", "invalid_arguments", map[string]any{"person_ids": []int64{ben}, "date": date, "text": "  "}},
		{"snooze_person_reminder", "invalid_arguments", map[string]any{"reminder_id": 1, "until": "tomorrow"}},
		{"add_person_reminder", "reminder_date_missing", map[string]any{"person_id": ben, "text": "Send deck"}},
		{"add_person_reminder", "invalid_reminder", map[string]any{"person_id": ben, "text": "Send deck tomorrow", "title": "Deck"}},
		{"add_person_reminder", "not_found", map[string]any{"person_id": 999999, "title": "Deck", "due_date": date}},
	} {
		assert.Equal(t, tc.code, loopToolFailure(t, call(tc.name, tc.args))["error"])
	}
	assert.Len(t, approvals, before)
	action = "decline"
	assert.True(t, call("add_person_reminder", map[string]any{"person_id": ada.ID, "title": "Declined", "due_date": date}).IsError)
	require.Len(t, approvals, before+1)
	list := func(args map[string]any) []generated.PersonReminder {
		return loopToolOutput[generated.PersonRemindersResponse](t, call("list_person_reminders", args)).Reminders
	}
	assert.Empty(t, list(map[string]any{}))
	action = "accept"
	added := loopToolOutput[generated.PersonReminder](t, call("add_person_reminder", map[string]any{"person_id": ada.ID, "text": "Send the deck next Tuesday"}))
	assert.Equal(t, "Send the deck", added.Title)
	require.Len(t, approvals, before+2)
	assert.JSONEq(t, fmt.Sprintf(`{"operation":"add_person_reminder","person_id":%d,"person_name":"Ada","title":%q,"due_date":%q}`, ada.ID, added.Title, added.DueDate), approvals[before+1])
	body, _ := createBody.Load().(string)
	assert.JSONEq(t, fmt.Sprintf(`{"title":%q,"due_date":%q}`, added.Title, added.DueDate), body)
	assert.Equal(t, []generated.PersonReminder{added}, list(map[string]any{"person_id": ada.ID, "due_on_or_before": added.DueDate}))
	const until = "2099-12-01"
	decisionApproval := func(name, extra string) string {
		return fmt.Sprintf(`{"operation":%q,"reminder_id":%d,"person_name":"Ada","title":%q%s}`, name, added.ID, added.Title, extra)
	}
	action = "decline"
	assert.True(t, call("snooze_person_reminder", map[string]any{"reminder_id": added.ID, "until": until}).IsError)
	assert.True(t, call("complete_person_reminder", map[string]any{"reminder_id": added.ID}).IsError)
	require.Len(t, approvals, before+4)
	assert.JSONEq(t, decisionApproval("snooze_person_reminder", fmt.Sprintf(`,"effective_date":%q,"until":%q`, added.DueDate, until)), approvals[before+2])
	assert.JSONEq(t, decisionApproval("complete_person_reminder", fmt.Sprintf(`,"effective_date":%q`, added.DueDate)), approvals[before+3])
	assert.Equal(t, []generated.PersonReminder{added}, list(map[string]any{"include_completed": true}))
	action = "accept"
	snoozed := loopToolOutput[generated.PersonReminder](t, call("snooze_person_reminder", map[string]any{"reminder_id": added.ID, "until": until}))
	assert.Equal(t, until, snoozed.EffectiveDate)
	assert.Empty(t, list(map[string]any{"due_on_or_before": added.DueDate}))
	done := loopToolOutput[generated.PersonReminder](t, call("complete_person_reminder", map[string]any{"reminder_id": added.ID}))
	assert.NotNil(t, done.CompletedAt)
	assert.Empty(t, list(map[string]any{}))
	assert.Equal(t, []generated.PersonReminder{done}, list(map[string]any{"include_completed": true}))
	require.Len(t, approvals, before+6)
	action = "decline"
	assert.True(t, call("complete_person_reminder", map[string]any{"reminder_id": added.ID}).IsError)
	require.Len(t, approvals, before+7)
	assert.JSONEq(t, decisionApproval("complete_person_reminder", fmt.Sprintf(`,"effective_date":%q,"completed_at":%q`, until, done.CompletedAt.Format(time.RFC3339Nano))), approvals[before+6])
	assert.Equal(t, "not_found", loopToolFailure(t, call("complete_person_reminder", map[string]any{"reminder_id": 999999}))["error"])
	assert.Equal(t, "not_found", loopToolFailure(t, call("snooze_person_reminder", map[string]any{"reminder_id": 999999, "until": until}))["error"])
	assert.Len(t, approvals, before+7)
	action = "accept"
	explicit := loopToolOutput[generated.PersonReminder](t, call("add_person_reminder", map[string]any{"person_id": ben, "title": "Call", "due_date": date}))
	assert.Equal(t, date, explicit.DueDate)
	require.Len(t, approvals, before+8)
	assert.Contains(t, approvals[before+7], `"person_name":"unnamed person"`)

	// A full page of earlier reminders puts this one on the list's second page.
	for range store.ActivityMaxLimit {
		_, err := f.Store.CreatePersonReminderContext(t.Context(), store.PersonReminderInput{PersonID: ada.ID, Title: "Earlier", DueDate: "2000-01-01"})
		require.NoError(t, err)
	}
	action = "decline"
	assert.True(t, call("complete_person_reminder", map[string]any{"reminder_id": explicit.ID}).IsError)
	require.Len(t, approvals, before+9)
	assert.Contains(t, approvals[before+8], `"title":"Call"`)
}

func TestMCPPersonReminderDiscovery(t *testing.T) {
	backend, _ := personRecordFixture(t)
	caps, err := backend.client.MCPCapabilities(t.Context())
	require.NoError(t, err)
	for _, tc := range []struct{ id, name, query, body string }{
		{"createDayEntry", "log_person_note", "", "author"},
		{"getPersonProfile", "log_person_note", "", ""},
		{"listReminders", "list_person_reminders", "due_on_or_before", ""},
		{"createPersonReminder", "add_person_reminder", "dry_run", "due_date"},
		{"completeReminder", "complete_person_reminder", "", ""},
		{"listReminders", "complete_person_reminder", "include_completed", ""},
		{"listReminders", "complete_person_reminder", "limit", ""},
		{"listReminders", "snooze_person_reminder", "offset", ""},
		{"snoozeReminder", "snooze_person_reminder", "", "until"},
	} {
		require.Contains(t, backend.capabilities(), tc.name)
		for i, route := range caps.Routes {
			if route.OperationID != tc.id {
				continue
			}
			missing := func() {
				t.Helper()
				assert.NotContains(t, newDaemonMCPOperations(backend.client, caps).capabilities(), tc.name)
			}
			caps.Routes[i].OperationID = ""
			missing()
			caps.Routes[i] = route
			if tc.query != "" {
				caps.Routes[i].QueryParameters = slices.DeleteFunc(slices.Clone(route.QueryParameters), func(key string) bool { return key == tc.query })
				missing()
				caps.Routes[i] = route
			}
			if tc.body != "" {
				caps.Routes[i].RequestProperties = slices.DeleteFunc(slices.Clone(route.RequestProperties), func(key string) bool { return key == tc.body })
				missing()
				caps.Routes[i] = route
			}
		}
	}
}
