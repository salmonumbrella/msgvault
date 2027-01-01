package directory_test

import (
	"encoding/json"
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
	"go.kenn.io/msgvault/internal/testutil/activityfixture"
)

func TestAskPostalPlaces(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ana := createAddressPerson(t, st, "Ana", "", &store.PersonAddressInput{Locality: new("Lisbon")})
	ben := createAddressPerson(t, st, "Ben", "Porto, PT", &store.PersonAddressInput{FreeText: new("Toronto, ON")})
	lon := createAddressPerson(t, st, "Lon", "", &store.PersonAddressInput{Locality: new("London")})
	rem := createAddressPerson(t, st, "Rem", "Remote", nil)
	for _, tc := range []struct {
		place, label, marked string
		ids                  []int64
	}{
		{"Portugal", "Place", "Portugal", []int64{ana, ben}},
		{"Ontario", "Place", "Ontario", []int64{ben}},
		{"the UK", "Place", "United Kingdom", []int64{lon}},
		{"Lisbon", "Address", "Lisbon", []int64{ana}},
		{"Remote", "Address", "Remote", []int64{rem}},
	} {
		body, err := json.Marshal(directory.AskPeopleRequest{Question: "Who do I know in " + tc.place + "?"})
		require.NoError(t, err)
		w := organizationRequest(t, srv, http.MethodPost, directory.PeoplePath+"/ask", body, "")
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var answer peopleask.Answer
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
		assert.Equal(t, []peopleask.Facet{{Kind: "place", Value: tc.place}}, answer.Understood)
		var got []int64
		for _, r := range answer.Results {
			got = append(got, r.Person.ID)
			require.Len(t, r.Matched, 1)
			assert.Equal(t, tc.label, r.Matched[0].Label)
			assert.Contains(t, r.Matched[0].Segments, peopleask.Segment{Text: tc.marked, Match: true})
		}
		assert.Equal(t, tc.ids, got, tc.place)
	}
}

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
