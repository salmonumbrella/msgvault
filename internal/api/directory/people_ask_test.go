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

func TestAskPeople(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	jon, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{
		Name: "Jonathan Smith", Address: "Lisbon, Portugal", Org: "Northwind", Title: "Software engineer", Note: "Loves natural wine",
		Emails: []store.PersonCreateContact{{Value: "jon@example.com"}}, Phones: []store.PersonCreateContact{{Value: "+12025550123"}},
	})
	require.NoError(t, err)
	_, err = st.AddPersonCategoryContext(t.Context(), jon.ID, store.PersonCategoryInput{OriginalValue: "Wine club", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
	require.NoError(t, err)
	bob, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Bob Example", Org: "Touch"})
	require.NoError(t, err)
	const path = directory.PeoplePath + "/ask"
	for _, tc := range []struct {
		question, field, marked string
		approximate             bool
	}{
		{"Who do I know in Lisbon?", "place", "Lisbon", false},
		{"Who currently works at Northwind?", "organization", "Northwind", false},
		{"Who is in Wine club?", "category", "Wine club", false},
		{`category:"wine club"`, "category", "Wine club", false},
		{"555-0123", "phone", "+12025550123", false},
		{"Jonathan Smith", "name", "Jonathan Smith", false},
		{"Jonathon Smith", "name", "Jonathan Smith", true},
		{"JON@example.com", "email", "jon@example.com", false},
		{"(202) 555-0123", "phone", "+12025550123", false},
		{"Who loves natural wine?", "note", "natural", false},
		{"software engineer Northwind", "title", "engineer", false},
	} {
		t.Run(tc.question, func(t *testing.T) {
			body, err := json.Marshal(directory.AskPeopleRequest{Question: tc.question})
			require.NoError(t, err)
			w := organizationRequest(t, srv, http.MethodPost, path, body, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
			var answer peopleask.Answer
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
			require.Len(t, answer.Results, 1, answer)
			got := answer.Results[0]
			assert.Equal(t, jon.ID, got.Person.ID)
			assert.Equal(t, tc.approximate, got.Approximate)
			for _, m := range got.Matched {
				if m.Field == tc.field {
					assert.Contains(t, m.Segments, peopleask.Segment{Text: tc.marked, Match: true})
					return
				}
			}
			assert.Fail(t, "missing matched field", "%+v", got.Matched)
		})
	}
	ctx := t.Context()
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
	for _, tc := range []struct {
		question, general string
		id                int64
	}{
		{"Who haven’t I contacted in over 3 months?", "not_contacted_3_months", bob.ID},
		{"Who am I overdue to contact?", "overdue", jon.ID},
		{"Who am I keeping in touch with?", "keeping_in_touch", jon.ID},
		{"Who am I not keeping in touch with?", "not_keeping_in_touch", bob.ID},
		{"Who is missing an email address?", "missing_email", bob.ID},
		{"Who is missing a phone number?", "missing_phone", bob.ID},
		{"Who is missing a location?", "missing_place", bob.ID},
	} {
		t.Run(tc.question, func(t *testing.T) {
			body, err := json.Marshal(directory.AskPeopleRequest{Question: tc.question})
			require.NoError(t, err)
			w := organizationRequest(t, srv, http.MethodPost, path, body, "")
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			var answer peopleask.Answer
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &answer))
			assert.Equal(t, tc.general, answer.General)
			assert.Empty(t, answer.Understood)
			require.Len(t, answer.Results, 1, answer)
			person := answer.Results[0].Person
			assert.Equal(t, tc.id, person.ID)
			if tc.id == jon.ID {
				assert.Equal(t, store.CadenceOverdue, person.Cadence.Status)
				assert.Equal(t, &last, person.LastContactAt)
			}
		})
	}
}

func TestAskPeopleQuestionLength(t *testing.T) {
	t.Parallel()
	srv, _ := newOrganizationTestServerWithStore(t)
	for _, n := range []int{0, 1, 500, 501} {
		body, err := json.Marshal(directory.AskPeopleRequest{Question: " " + strings.Repeat("李", n) + " "})
		require.NoError(t, err)
		w := organizationRequest(t, srv, http.MethodPost, directory.PeoplePath+"/ask", body, "")
		if n == 0 || n > 500 {
			assert.Equal(t, http.StatusBadRequest, w.Code)
			assert.Contains(t, w.Body.String(), "invalid_question")
		} else {
			assert.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}
	}
}
