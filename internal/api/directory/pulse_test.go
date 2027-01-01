package directory_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"testing"
	"time"
	_ "time/tzdata"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

type failingPulseStore struct{ *store.Store }

func (failingPulseStore) UpcomingPersonDatesContext(context.Context, time.Time) ([]store.UpcomingPersonDate, error) {
	return nil, errors.New("date query failed")
}

func TestPulseUnavailable(t *testing.T) {
	st := testutil.NewTestStore(t)
	for name, backend := range map[string]api.MessageStore{
		"date query fails": failingPulseStore{st},
		"no query":         struct{ api.MessageStore }{st},
	} {
		t.Run(name, func(t *testing.T) {
			srv := newDirectoryHTTPServer(t, backend)
			response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse", nil, "")
			assert.Equal(t, http.StatusServiceUnavailable, response.Code, response.Body.String())
		})
	}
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
	response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse", nil, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var got directory.PulseResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
	assert.Equal(t, "2018-11-04", got.Today)
	assert.Equal(t, "America/Sao_Paulo", got.Timezone)
	assert.Equal(t, []store.UpcomingPersonDate{{
		PersonID: id, DisplayName: new("Alice Example"), DateKind: store.PersonDateCustom, Label: new("First meeting"), On: got.Today, Years: new(8),
	}}, got.Dates)
}

func newPulseServer(t *testing.T, st *store.Store, zone string, now time.Time) *api.Server {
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
	st := testutil.NewTestStore(t)
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	srv := newPulseServer(t, st, "UTC", now)
	ids := make([]int64, store.DefaultDirectoryPeopleLimit+1)
	for i := range ids {
		participant, err := st.EnsureParticipantByIdentifier("email", fmt.Sprintf("person%d@example.test", i), fmt.Sprintf("Person %d", i))
		require.NoError(t, err)
		person, _, err := st.CreatePersonFromParticipantContext(ctx, participant)
		require.NoError(t, err)
		ids[i] = person.ID
		_, err = st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
			PersonID: person.ID, DefinitionSlug: store.AttributeSlugContactFrequency,
			Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(7))}, Source: store.ProvenanceUser,
		})
		require.NoError(t, err)
	}
	revisions, err := activityrepo.New(st).ContactRevisionsContext(ctx)
	require.NoError(t, err)
	activityfixture.SeedReconciledEpoch(t, st, revisions)
	for i, id := range ids {
		last := now.AddDate(0, 0, -8).Add(time.Duration(i) * time.Minute)
		_, err := st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO person_contact_state (
 person_id, last_contact_channel, last_contact_at, interaction_count, identity_revision, account_identity_revision
 ) VALUES (?, 'email', ?, 1, ?, ?)`), id, last, revisions.IdentityRevision, revisions.AccountIdentityRevision)
		require.NoError(t, err)
	}
	_, err = st.AddPersonDateContext(ctx, ids[0], store.PersonDateInput{
		DateKind: store.PersonDateBirthday, Date: storetest.PartialDate(0, int(now.Month()), now.Day()),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	pulse := func() directory.PulseResponse {
		t.Helper()
		response := organizationRequest(t, srv, http.MethodGet, "/api/v1/pulse", nil, "")
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		var got directory.PulseResponse
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))
		if got.PeopleNextCursor == "" {
			assert.NotContains(t, response.Body.String(), "people_next_cursor")
		}
		return got
	}
	first := pulse()
	require.Len(t, first.Dates, 1)
	assert.Equal(t, ids[0], first.Dates[0].PersonID)
	assert.Equal(t, ids[:store.DefaultDirectoryPeopleLimit], storetest.DirectoryPersonIDs(first.People))
	require.NotEmpty(t, first.PeopleNextCursor)
	response := organizationRequest(t, srv, http.MethodGet, directory.PeoplePath+"/directory?cadence=overdue&sort=most_overdue&cursor="+url.QueryEscape(first.PeopleNextCursor), nil, "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	var next directory.DirectoryPeopleResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &next))
	assert.Equal(t, ids[store.DefaultDirectoryPeopleLimit:], storetest.DirectoryPersonIDs(next.People))
	assert.Empty(t, next.NextCursor)

	input := store.PersonDateInput{DateKind: store.PersonDateDeath, Date: storetest.PartialDate(2020, 0, 0),
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceExtraction}}
	_, err = st.AddPersonDateContext(ctx, ids[0], input)
	require.NoError(t, err)
	checkVisible := func() {
		t.Helper()
		got := pulse()
		assert.Equal(t, first.Dates, got.Dates)
		assert.Equal(t, ids[:store.DefaultDirectoryPeopleLimit], storetest.DirectoryPersonIDs(got.People))
		assert.NotEmpty(t, got.PeopleNextCursor)
	}
	checkVisible()
	input.Envelope.Source = store.ProvenanceUser
	death, err := st.AddPersonDateContext(ctx, ids[0], input)
	require.NoError(t, err)
	confirmed := pulse()
	assert.Empty(t, confirmed.Dates)
	assert.Equal(t, ids[1:], storetest.DirectoryPersonIDs(confirmed.People))
	assert.Empty(t, confirmed.PeopleNextCursor)
	require.NoError(t, st.SupersedePersonDateContext(ctx, ids[0], death.Envelope.ID, nil))
	checkVisible()
}
