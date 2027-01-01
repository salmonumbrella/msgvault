package directory_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/peopleask"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/store/activityrepo"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestAskPeople(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	jon, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Jonathan Smith", Address: "Lisbon, Portugal"})
	require.NoError(t, err)
	_, err = st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Bob Example"})
	require.NoError(t, err)
	const path = directory.PeoplePath + "/ask"
	ask := func(question string) peopleask.Answer {
		t.Helper()
		body, err := json.Marshal(directory.AskPeopleRequest{Question: question})
		require.NoError(t, err)
		w := organizationRequest(t, srv, http.MethodPost, path, body, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
		var answer peopleask.Answer
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
		require.Len(t, answer.Results, 1, answer)
		assert.Equal(t, jon.ID, answer.Results[0].Person.ID)
		return answer
	}
	lisbon := ask("Who do I know in Lisbon?")
	matched := lisbon.Results[0].Matched
	require.Len(t, matched, 1)
	assert.Equal(t, "place", matched[0].Field)
	assert.Contains(t, matched[0].Segments, peopleask.Segment{Text: "Lisbon", Match: true})

	rev, err := activityrepo.New(st).ContactRevisionsContext(ctx)
	require.NoError(t, err)
	activityfixture.SeedReconciledEpoch(t, st, rev)
	last := time.Now().UTC().AddDate(0, 0, -30).Truncate(time.Second)
	_, err = st.DB().ExecContext(ctx, st.Rebind(`INSERT INTO person_contact_state
 (person_id,last_contact_at,interaction_count,identity_revision,account_identity_revision)
 VALUES (?,?,1,?,?)`), jon.ID, last, rev.IdentityRevision, rev.AccountIdentityRevision)
	require.NoError(t, err)
	_, err = st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
		PersonID: jon.ID, DefinitionSlug: store.AttributeSlugContactFrequency,
		Value: store.AttributeValue{Type: store.AttributeValueInteger, Integer: new(int64(21))}, Source: store.ProvenanceUser})
	require.NoError(t, err)
	overdue := ask("Who am I overdue to contact?")
	assert.Equal(t, "overdue", overdue.General)
	assert.Empty(t, overdue.Understood)
	person := overdue.Results[0].Person
	assert.Equal(t, store.CadenceOverdue, person.Cadence.Status)
	assert.Equal(t, &last, person.LastContactAt)

	for _, n := range []int{0, 1, 500, 501} {
		body, err := json.Marshal(directory.AskPeopleRequest{Question: " " + strings.Repeat("李", n) + " "})
		require.NoError(t, err)
		w := organizationRequest(t, srv, http.MethodPost, path, body, "")
		if n == 0 || n > 500 {
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), "invalid_question")
		} else {
			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}
	}
}

func TestAskPeopleByMessages(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	fixture := storetest.NewOn(t, st)
	require.NoError(t, st.AddAccountIdentity(fixture.Source.ID, storetest.OwnerAddress, "manual"))
	newest := time.Date(2026, 7, 1, 12, 0, 0, 0, time.UTC)
	ana, err := st.EnsureParticipant("ana@example.test", "Ana", "example.test")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipantContext(ctx, ana)
	require.NoError(t, err)
	fixture.IndexedEmail("a", "ana@example.test", "Natural wine", newest.Add(-time.Hour))
	id := fixture.IndexedEmail("b", "ana@example.test", "Natural wine", newest)
	owner, err := st.EnsureParticipant(storetest.OwnerAddress, "Owner", "example.com")
	require.NoError(t, err)
	_, _, err = st.CreatePersonFromParticipantContext(ctx, owner)
	require.NoError(t, err)
	fixture.IndexedEmail("c", storetest.OwnerAddress, "Natural wine", newest)
	fixture.IndexedEmail("d", "guest@example.test", "Natural wine", newest)
	w := organizationRequest(t, srv, http.MethodPost, directory.PeoplePath+"/ask", []byte(`{"question":"Who loves natural wine?"}`), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var answer peopleask.Answer
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
	require.Len(t, answer.Results, 1, answer)
	assert.Equal(t, person.ID, answer.Results[0].Person.ID)
	assert.Equal(t, &peopleask.MessageEvidence{Count: 2, MessageID: id, SentAt: &newest, Subject: "Natural wine"}, answer.Results[0].Messages)
	assert.Equal(t, []string{"natural", "wine"}, answer.MessageTerms)
	assert.Nil(t, answer.Lanes)
}

type failedTopicSearch struct{ *store.Store }

func (failedTopicSearch) SearchTopicMessageIDsContext(context.Context, []string, *time.Time, *time.Time, int) ([]int64, int64, bool, error) {
	return nil, 0, false, errors.New("search failed")
}

func TestAskPeopleSearchFailure(t *testing.T) {
	t.Parallel()
	st := testutil.NewTestStore(t)
	srv := newDirectoryHTTPServer(t, failedTopicSearch{st})
	person, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Ana", Address: "Porto"})
	require.NoError(t, err)
	w := organizationRequest(t, srv, http.MethodPost, directory.PeoplePath+"/ask", []byte(`{"question":"Porto"}`), "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var a peopleask.Answer
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &a))
	require.Len(t, a.Results, 1)
	assert.Equal(t, person.ID, a.Results[0].Person.ID)
	assert.Equal(t, &peopleask.Lanes{Messages: "unavailable"}, a.Lanes)
}
