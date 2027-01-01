package cmd

import (
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/loops"
	mcpserver "go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestMCPPulse(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2024, 12, 30, 12, 0, 0, 0, time.UTC)
	f, backend, anchor := loopOperationFixtureWithClock(t, func() time.Time { return now })
	session := loopOperationMCPSession(t, backend, nil, nil)
	read := func() mcpserver.PulseBriefing {
		t.Helper()
		result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: "get_pulse", Arguments: map[string]any{}})
		require.NoError(t, err)
		return loopToolOutput[mcpserver.PulseBriefing](t, result)
	}
	alex, _, err := f.Store.CreatePersonFromParticipantContext(ctx, f.EnsureParticipant("alex@example.test", "", "example.test"))
	require.NoError(t, err)
	_, err = f.Store.AddPersonDateContext(ctx, alex.ID, store.PersonDateInput{
		DateKind: store.PersonDateBirthday, Date: storetest.PartialDate(0, 1, 2),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	remind := func(date string) {
		t.Helper()
		_, err := f.Store.CreatePersonReminderContext(ctx, store.PersonReminderInput{PersonID: alex.ID, Title: "Call", DueDate: date})
		require.NoError(t, err)
	}
	remind("2024-12-31")
	remind("2024-12-30")
	remind("2024-12-28")
	promise := func(thread, body string) peoplesweep.CommitmentRead {
		t.Helper()
		id := f.PersistEmail(storetest.EmailSpec{
			Thread: thread, From: storetest.OwnerAddress, To: []string{"kim@example.test"},
			Body: body, SentAt: now.AddDate(0, 0, -2),
		})
		return peoplesweep.CommitmentRead{
			MessageID: id, BodySHA256: store.CommitmentBodyHash(body),
			Promises: []peoplesweep.CommitmentPromise{{Summary: "Send", Quote: body, End: int64(len([]rune(body)))}},
		}
	}
	// Only the first loops page includes commitments.
	require.NoError(t, f.Store.SaveCommitmentReads(ctx, []peoplesweep.CommitmentRead{promise("short", "I will send it.")}))
	assert.Empty(t, read().Replies.Commitments)

	// The fixture already has one older unanswered question. Fill the first page.
	for i := range loops.MaxLimit - 1 {
		f.PersistEmail(storetest.EmailSpec{
			Thread: fmt.Sprintf("asked-%d", i), From: storetest.OwnerAddress, To: []string{"sam@example.test"},
			Body: "Are you free?", SentAt: now.AddDate(0, 0, -19),
		})
	}
	first := read()
	assert.Equal(t, "2024-12-30", first.Today)
	assert.Equal(t, "UTC", first.Timezone)
	require.Len(t, first.Dates, 1)
	assert.Equal(t, "birthday", first.Dates[0].DateKind)
	assert.Equal(t, int64(3), first.Dates[0].DaysUntil)
	require.Len(t, first.Replies.Items, 1)
	assert.Equal(t, anchor, first.Replies.Items[0].AnchorMessageID)
	assert.Len(t, first.Replies.BehindSources, 1)
	assert.False(t, first.Replies.Truncated)
	require.Len(t, first.Reminders, 2)
	assert.Empty(t, first.Reminders[0].PersonName)
	assert.Equal(t, "2024-12-28", first.Reminders[0].EffectiveDate)
	assert.Equal(t, first.Today, first.Reminders[1].EffectiveDate)
	assert.False(t, first.RemindersTruncated)

	var people []int64
	for i := range 11 {
		address := fmt.Sprintf("friend%d@example.test", i)
		person := storetest.MustNamedPersonID(t, f, address, "Friend")
		people = append(people, person)
		_, err := f.Store.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
			PersonID: person, DefinitionSlug: store.AttributeSlugContactFrequency, Source: store.ProvenanceUser,
			Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(1))},
		})
		require.NoError(t, err)
		f.PersistEmail(storetest.EmailSpec{Thread: address, From: storetest.OwnerAddress, To: []string{address}, Body: "Hello", SentAt: now.AddDate(0, 0, -18)})
		f.PersistEmail(storetest.EmailSpec{Thread: address, From: address, To: []string{storetest.OwnerAddress}, Body: "Can you call?", SentAt: now.AddDate(0, 0, i-14)})
	}
	projector, err := activity.NewProjector(activityrepo.New(f.Store), activity.Options{Timezone: "UTC"})
	require.NoError(t, err)
	_, err = projector.RunOnce(ctx)
	require.NoError(t, err)
	for range 19 {
		remind("2024-12-29")
	}
	full := read()
	require.Len(t, full.People, 10)
	for i, person := range full.People {
		assert.Equal(t, people[i], person.ID)
	}
	assert.Equal(t, int64(11), full.CadenceCoverage.Overdue)
	require.Len(t, full.Replies.Items, 10)
	assert.True(t, full.Replies.Items[0].OwedSinceAt.Equal(now.AddDate(0, 0, -14)))
	for _, reply := range full.Replies.Items {
		assert.Equal(t, "reply_owed", string(reply.Kind))
	}
	assert.True(t, full.Replies.Truncated)
	require.Len(t, full.Reminders, 20)
	assert.Equal(t, "2024-12-29", full.Reminders[19].EffectiveDate)
	assert.True(t, full.RemindersTruncated)

	// The first loops page can exceed 1 MiB from promise quotes alone.
	body := "I will send " + strings.Repeat("資料", 990)
	var promises []peoplesweep.CommitmentRead
	for i := range loops.MaxLimit {
		promises = append(promises, promise(fmt.Sprintf("promise-%d", i), body))
	}
	require.NoError(t, f.Store.SaveCommitmentReads(ctx, promises))
	replies := read().Replies
	assert.Equal(t, full.Replies.Items, replies.Items)

	// A fresh message leaves coverage incomplete even though another page exists.
	f.PersistEmail(storetest.EmailSpec{Thread: "fresh", From: storetest.OwnerAddress, To: []string{"sam@example.test"}, Body: "Ready?", SentAt: now.Add(-time.Hour)})
	t.Cleanup(loops.OverrideListEvidenceBudgetForTest(0))
	partial := read().Replies
	assert.True(t, partial.CoverageIncomplete)
	assert.True(t, partial.Truncated)
	assert.Empty(t, partial.Items)
}

func TestMCPPulseDiscovery(t *testing.T) {
	for _, missing := range []struct{ route, param string }{
		{"getPulse", ""}, {"listLoops", "limit"}, {"listLoops", "cursor"},
		{"listReminders", "limit"}, {"listReminders", "due_on_or_before"},
	} {
		caps := api.MCPCapabilities(api.OpenAPIDocument(), false)
		for i := range caps.Routes {
			route := &caps.Routes[i]
			if route.OperationID == missing.route {
				if missing.param == "" {
					route.OperationID = ""
				} else {
					route.QueryParameters = slices.DeleteFunc(route.QueryParameters, func(p string) bool { return p == missing.param })
				}
			}
		}
		assert.NotContains(t, newDaemonMCPOperations(nil, &caps).capabilities(), "get_pulse", missing)
	}
}

func TestMCPPulseRefusal(t *testing.T) {
	for _, tc := range []struct{ route, want string }{
		{"pulse", "pulse_unavailable"},
		{"loops", "server_busy"},
		{"reminders", "query_timeout"},
	} {
		t.Run(tc.route, func(t *testing.T) {
			opts := api.ServerOptions{Config: config.NewDefaultConfig(), Logger: slog.New(slog.DiscardHandler)}
			mux := http.NewServeMux()
			if tc.route != "pulse" {
				opts.Store = &storeAPIAdapter{store: lendTestArchive(t)}
				mux.HandleFunc("/api/v1/"+tc.route, func(w http.ResponseWriter, r *http.Request) {
					http.Error(w, fmt.Sprintf(`{"error":%q}`, tc.want), http.StatusServiceUnavailable)
				})
			}
			fixture := api.NewServerWithOptions(opts)
			mux.Handle("/", fixture.Router())
			backend := sourceOperationHandlerFixture(t, fixture, mux)
			session := loopOperationMCPSession(t, backend, nil, nil)
			result, err := session.CallTool(t.Context(), &sdkmcp.CallToolParams{Name: "get_pulse", Arguments: map[string]any{}})
			require.NoError(t, err)
			assert.Equal(t, tc.want, loopToolFailure(t, result)["error"])
		})
	}
}
