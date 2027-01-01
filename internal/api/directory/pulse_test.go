package directory_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/activity"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/calendarwindow"
	"go.kenn.io/msgvault/internal/calrecur"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/meetinglink"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/pkg/client"
	"go.kenn.io/msgvault/pkg/client/generated"
)

type failingPulseStore struct{ *store.Store }

func (failingPulseStore) UpcomingPersonDatesContext(context.Context, time.Time) ([]store.UpcomingPersonDate, error) {
	return nil, errors.New("date query failed")
}

type failingActivityStore struct {
	*store.Store

	err error
}

func (s failingActivityStore) PulseActivityContext(context.Context, time.Time) ([]store.PulseActivityDay, int, error) {
	return nil, 0, s.err
}

func TestPulseUnavailable(t *testing.T) {
	st := testutil.NewTestStore(t)
	for name, backend := range map[string]api.MessageStore{
		"date query fails":     failingPulseStore{st},
		"activity query fails": failingActivityStore{st, errors.New("activity query failed")},
		"no query":             struct{ api.MessageStore }{st},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newDirectoryHTTPServer(t, backend)
			response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse", nil, "")
			assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
		})
	}
}

// A calendar too large to expand costs activity and the streak, not the page.
func TestPulseTooManyRepeatingMeetings(t *testing.T) {
	st := testutil.NewTestStore(t)
	storetest.NewPerson(t, st)
	srv := newPulseServer(t, failingActivityStore{st, fmt.Errorf("%w: more than 2000 recurring series overlap the window", calendarwindow.ErrQueryTooBroad)},
		"UTC", time.Date(2026, 9, 17, 12, 0, 0, 0, time.UTC))
	response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse", nil, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	assert.NotContains(t, response.Body.String(), `"activity"`)
	var got directory.PulseResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
	assert.Zero(t, got.Streak)
	assert.Equal(t, 1, got.CadenceCoverage.Total)
}

func TestPulseActivityTimezone(t *testing.T) {
	st := testutil.NewTestStore(t)
	id := storetest.NewPerson(t, st)
	_, err := st.AddPersonDateContext(t.Context(), id, store.PersonDateInput{
		DateKind: store.PersonDateCustom, Label: new("First meeting"), Date: storetest.PartialDate(2010, 11, 4),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	// São Paulo skipped midnight on November 4. At 23:00 there, UTC is already November 5.
	srv := newPulseServer(t, st, "America/Sao_Paulo", time.Date(2018, 11, 5, 1, 0, 0, 0, time.UTC))
	got := readPulse(t, srv, "")
	assert.False(t, got.Stale)
	assert.Equal(t, []store.PulseActivityDay{}, got.Activity)
	assert.Zero(t, got.Streak)
	assert.Equal(t, "2018-11-04", got.Today)
	assert.Equal(t, "America/Sao_Paulo", got.Timezone)
	assert.Equal(t, []store.UpcomingPersonDate{{
		PersonID: id, DisplayName: new("Alice Example"), DateKind: store.PersonDateCustom, Label: new("First meeting"), On: got.Today, Years: new(8),
	}}, got.Dates)
}

func TestPulseEveningActivity(t *testing.T) {
	const zone = "America/Los_Angeles"
	f, project := pulseFixture(t, zone)
	contact := f.EnsureParticipant("contact@example.test", "Contact", "example.test")
	listedPerson(t, f.Store, contact)
	// 21:00 on September 16 in Los Angeles.
	at := time.Date(2026, 9, 17, 4, 0, 0, 0, time.UTC)
	pulseMessage(t, f, contact, at)
	project()
	got := readPulse(t, newPulseServer(t, f.Store, zone, at.Add(time.Hour)), "")
	assert.Equal(t, "2026-09-16", got.Today)
	assert.Equal(t, []store.PulseActivityDay{{Date: got.Today, Email: 1}}, got.Activity)
	assert.Equal(t, 1, got.Streak)
}

func newPulseServer(t *testing.T, st api.MessageStore, zone string, now time.Time) *api.Server {
	t.Helper()
	cfg := &config.Config{HomeDir: t.TempDir()}
	cfg.Activity.Timezone = zone
	srv := api.NewServerWithOptions(api.ServerOptions{
		Config: cfg, Store: st, Logger: slog.New(slog.DiscardHandler),
		Clock: func() time.Time { return now },
	})
	// Cleanup runs after the test context is canceled.
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	return srv
}

func TestPulseOverduePeople(t *testing.T) {
	ctx := t.Context()
	f, project := pulseFixture(t, "UTC")
	st := f.Store
	now := time.Now().UTC()
	srv := newPulseServer(t, st, "UTC", now)
	ids := make([]int64, store.DefaultDirectoryPeopleLimit+1)
	for i := range ids {
		participant := f.EnsureParticipant(fmt.Sprintf("person%d@example.test", i), fmt.Sprintf("Person %d", i), "example.test")
		ids[i] = listedPerson(t, st, participant)
		pulseMessage(t, f, participant, now.AddDate(0, 0, -30).Add(time.Duration(i)*time.Minute))
	}
	project()
	_, err := st.AddPersonDateContext(ctx, ids[0], store.PersonDateInput{
		DateKind: store.PersonDateBirthday, Date: storetest.PartialDate(0, int(now.Month()), now.Day()),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	first := readPulse(t, srv, "")
	assert.False(t, first.Stale)
	assert.Equal(t, len(ids), first.CadenceCoverage.Overdue)
	require.Len(t, first.Dates, 1)
	assert.Equal(t, ids[0], first.Dates[0].PersonID)
	assert.Equal(t, ids[:store.DefaultDirectoryPeopleLimit], storetest.DirectoryPersonIDs(first.People))
	require.NotEmpty(t, first.PeopleNextCursor)
	t.Run("generated client pagination", func(t *testing.T) {
		server := httptest.NewServer(srv.Router())
		t.Cleanup(server.Close)
		c, err := client.New(server.URL)
		require.NoError(t, err)
		page, err := c.GetPulse(t.Context(), &generated.GetPulseRequestOptions{})
		require.NoError(t, err)
		require.Len(t, page.People, store.DefaultDirectoryPeopleLimit)
		require.NotNil(t, page.PeopleNextCursor)
		next, err := c.GetPulse(t.Context(), &generated.GetPulseRequestOptions{
			Query: &generated.GetPulseQuery{PeopleCursor: page.PeopleNextCursor},
		})
		require.NoError(t, err)
		require.Len(t, next.People, 1)
		assert.Equal(t, ids[len(ids)-1], next.People[0].ID)
		assert.Nil(t, next.PeopleNextCursor)
	})

	peoplePath := directory.PeoplePath + "/directory?cadence=overdue&sort=most_overdue"
	people := readDirectoryPage(t, srv, peoplePath)
	require.NotEmpty(t, people.NextCursor)
	for _, path := range []string{
		peoplePath + "&cursor=" + url.QueryEscape(first.PeopleNextCursor),
		"/api/v1/pulse?people_cursor=" + url.QueryEscape(people.NextCursor),
		"/api/v1/pulse?people_cursor=malformed!",
	} {
		response := organizationRequest(t, srv, http.MethodGet, path, nil, "")
		require.Equal(t, http.StatusBadRequest, response.Code)
		assertDirectoryPeopleError(t, response, "invalid_cursor")
	}

	// A stale date beyond the first page still affects the overall count.
	require.NoError(t, activityrepo.New(st).MarkContactStateDirtyContext(ctx, ids[len(ids)-1]))
	partial := readPulse(t, srv, "")
	assert.True(t, partial.Stale)
	require.Len(t, partial.People, store.DefaultDirectoryPeopleLimit)
	for _, person := range partial.People {
		assert.False(t, person.Cadence.Stale)
	}
	storetest.NewPerson(t, st)
	stale := readPulse(t, srv, "")
	require.NotEmpty(t, stale.PeopleNextCursor)
	assert.True(t, stale.Stale)
	assert.Equal(t, len(ids), stale.CadenceCoverage.Overdue)
	checkNext := func(wantStale bool) {
		t.Helper()
		next := readPulse(t, srv, stale.PeopleNextCursor)
		assert.Equal(t, wantStale, next.Stale)
		assert.Equal(t, len(ids), next.CadenceCoverage.Overdue)
		require.Equal(t, ids[store.DefaultDirectoryPeopleLimit:], storetest.DirectoryPersonIDs(next.People))
		assert.Equal(t, wantStale, next.People[0].Cadence.Stale)
		assert.Empty(t, next.PeopleNextCursor)
	}
	checkNext(true)
	project()
	checkNext(false)

	input := store.PersonDateInput{DateKind: store.PersonDateDeath, Date: storetest.PartialDate(2020, 0, 0),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceExtraction}}
	_, err = st.AddPersonDateContext(ctx, ids[0], input)
	require.NoError(t, err)
	checkVisible := func() {
		t.Helper()
		got := readPulse(t, srv, "")
		assert.Equal(t, first.Dates, got.Dates)
		assert.Equal(t, ids[:store.DefaultDirectoryPeopleLimit], storetest.DirectoryPersonIDs(got.People))
		assert.NotEmpty(t, got.PeopleNextCursor)
	}
	checkVisible()
	input.Envelope.Source = store.ProvenanceUser
	death, err := st.AddPersonDateContext(ctx, ids[0], input)
	require.NoError(t, err)
	confirmed := readPulse(t, srv, "")
	assert.Empty(t, confirmed.Dates)
	assert.Equal(t, ids[1:], storetest.DirectoryPersonIDs(confirmed.People))
	assert.Empty(t, confirmed.PeopleNextCursor)
	require.NoError(t, st.SupersedePersonDateContext(ctx, ids[0], death.Envelope.ID, nil))
	checkVisible()
}

func readPulse(t *testing.T, srv *api.Server, cursor string) directory.PulseResponse {
	t.Helper()
	response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse?people_cursor="+url.QueryEscape(cursor), nil, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var got directory.PulseResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
	if got.PeopleNextCursor == "" {
		assert.NotContains(t, response.Body.String(), "people_next_cursor")
	}
	return got
}

func readDirectoryPage(t *testing.T, srv *api.Server, path string) directory.DirectoryPeopleResponse {
	t.Helper()
	response := organizationRequest(t, srv, http.MethodGet, path, nil, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var got directory.DirectoryPeopleResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
	return got
}

func pulseFixture(t *testing.T, zone string) (*storetest.Fixture, func()) {
	t.Helper()
	f := storetest.New(t)
	require.NoError(t, f.Store.AddAccountIdentity(f.Source.ID, "owner@example.com", "manual"))
	projector, err := activity.NewProjector(activityrepo.New(f.Store), activity.Options{Timezone: zone})
	require.NoError(t, err)
	return f, func() {
		t.Helper()
		_, err := projector.RunOnce(t.Context())
		require.NoError(t, err)
	}
}

func listedPerson(t *testing.T, st *store.Store, participant int64) int64 {
	t.Helper()
	person, _, err := st.CreatePersonFromParticipantContext(t.Context(), participant)
	require.NoError(t, err)
	_, err = st.SetPersonAttributeValueContext(t.Context(), store.PersonAttributeValueInput{
		PersonID: person.ID, DefinitionSlug: store.AttributeSlugContactFrequency,
		Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(21))}, Source: store.ProvenanceUser,
	})
	require.NoError(t, err)
	return person.ID
}

func pulseMessage(t *testing.T, f *storetest.Fixture, contact int64, at time.Time) {
	t.Helper()
	owner := f.EnsureParticipant("owner@example.com", "Owner", "example.com")
	id := f.NewMessage().WithSentAt(at).Create(t, f.Store)
	require.NoError(t, f.Store.ReplaceMessageRecipients(id, "from", []int64{owner}, []string{"Owner"}))
	require.NoError(t, f.Store.ReplaceMessageRecipients(id, "to", []int64{contact}, []string{"Contact"}))
}

func TestPulseOverdueAfterSave(t *testing.T) {
	f, project := pulseFixture(t, "UTC")
	now := time.Now().UTC()
	srv := newPulseServer(t, f.Store, "UTC", now)
	contact := f.EnsureParticipant("contact@example.com", "Contact", "example.com")
	id := listedPerson(t, f.Store, contact)
	unknown := readPulse(t, srv, "")
	assert.Equal(t, 1, unknown.CadenceCoverage.Unknown)
	assert.Zero(t, unknown.CadenceCoverage.Overdue)
	assert.Empty(t, unknown.People)
	assert.False(t, unknown.Stale)
	checkOverdue := func(stale bool) {
		t.Helper()
		got := readPulse(t, srv, "")
		assert.Equal(t, stale, got.Stale)
		assert.Equal(t, 1, got.CadenceCoverage.Overdue)
		require.Equal(t, []int64{id}, storetest.DirectoryPersonIDs(got.People))
		assert.Equal(t, stale, got.People[0].Cadence.Stale)
	}
	pulseMessage(t, f, contact, now.AddDate(0, 0, -30))
	project()
	checkOverdue(false)
	storetest.NewPerson(t, f.Store)
	checkOverdue(true)
	people := readDirectoryPage(t, srv, directory.PeoplePath+"/directory?cadence=unknown&sort=most_overdue")
	require.Equal(t, []int64{id}, storetest.DirectoryPersonIDs(people.People))
	assert.True(t, people.People[0].Cadence.Stale)
	assert.Equal(t, store.CadenceUnknown, people.People[0].Cadence.Status)
	assert.Zero(t, people.CadenceCoverage.Overdue)
	project()
	checkOverdue(false)

	pulseMessage(t, f, contact, now)
	checkOverdue(true)
	project()
	got := readPulse(t, srv, "")
	assert.Empty(t, got.People)
	assert.Zero(t, got.CadenceCoverage.Overdue)
	assert.False(t, got.Stale)

	// A stale scheduled date can change the count even with no overdue rows.
	require.NoError(t, activityrepo.New(f.Store).MarkContactStateDirtyContext(t.Context(), id))
	assert.True(t, readPulse(t, srv, "").Stale)
	_, err := f.Store.AddPersonDateContext(t.Context(), id, store.PersonDateInput{
		DateKind: store.PersonDateDeath, Date: storetest.PartialDate(2020, 0, 0),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	assert.False(t, readPulse(t, srv, "").Stale)
}

func TestPulsePartialRebuildAfterSave(t *testing.T) {
	f, project := pulseFixture(t, "UTC")
	now := time.Now().UTC()
	srv := newPulseServer(t, f.Store, "UTC", now)
	existing := f.EnsureParticipant("existing@example.com", "Existing", "example.com")
	id := listedPerson(t, f.Store, existing)
	newcomer := f.EnsureParticipant("new@example.com", "New", "example.com")
	pulseMessage(t, f, newcomer, now.AddDate(-3, 0, 0))
	pulseMessage(t, f, existing, now.AddDate(0, 0, -30))
	pulseMessage(t, f, newcomer, now.AddDate(0, 0, -1))
	project()
	listedPerson(t, f.Store, newcomer)

	// Stop after the old message, before the rebuild reaches yesterday's contact.
	p, err := activity.NewProjector(activityrepo.New(f.Store), activity.Options{
		Timezone: "UTC", BatchSize: 1, MaxBatches: 1,
	})
	require.NoError(t, err)
	_, err = p.RunOnce(t.Context())
	require.ErrorIs(t, err, activity.ErrWorkRemaining)

	during := readPulse(t, srv, "")
	assert.True(t, during.Stale)
	assert.Equal(t, 1, during.CadenceCoverage.Unknown)
	assert.Equal(t, 1, during.CadenceCoverage.Overdue)
	assert.Equal(t, []int64{id}, storetest.DirectoryPersonIDs(during.People))

	project()
	after := readPulse(t, srv, "")
	assert.Zero(t, after.CadenceCoverage.Unknown)
	assert.Equal(t, []int64{id}, storetest.DirectoryPersonIDs(after.People))
}

func TestPulseDeletedFirstOccurrence(t *testing.T) {
	ctx := t.Context()
	f, person := activityfixture.New(t)
	first := time.Date(2026, 9, 1, 12, 0, 0, 0, time.UTC)
	project := func(kind string, at time.Time) int64 {
		t.Helper()
		msg := f.NewMessage().WithSentAt(at).Build()
		msg.MessageType = kind
		id, err := f.Store.UpsertMessage(msg)
		require.NoError(t, err)
		p := activityfixture.ForMessage(t, f, id, person, at)
		_, err = activityrepo.New(f.Store).ProjectActivityBatchContext(ctx, []activityrepo.Projection{p})
		require.NoError(t, err)
		return id
	}
	series := project("calendar_event", first)
	require.NoError(t, f.Store.UpsertMessageRawWithFormatContext(ctx, series, []byte(
		`{"id":"weekly","start":{"dateTime":"2026-09-01T12:00:00Z"},"end":{"dateTime":"2026-09-01T13:00:00Z"},"recurrence":["RRULE:FREQ=WEEKLY;COUNT=3","EXDATE:20260901T120000Z"]}`), "gcal_json"))
	srv := newPulseServer(t, f.Store, "UTC", first.AddDate(0, 0, 16))
	want := []store.PulseActivityDay{{Date: "2026-09-08", Meeting: 1}, {Date: "2026-09-15", Meeting: 1}}
	assert.Equal(t, want, readPulse(t, srv, "").Activity)
	note := project("meeting_transcript", first.AddDate(0, 0, 8))
	_, err := f.Store.DecideMeetingLinkContext(ctx,
		meetinglink.Ref{Kind: meetinglink.Event, MessageID: series, Identity: calrecur.Identity{Instant: first.AddDate(0, 0, 7)}},
		meetinglink.Ref{Kind: meetinglink.Message, MessageID: note}, "link")
	require.NoError(t, err)
	assert.Equal(t, want, readPulse(t, srv, "").Activity)
}
