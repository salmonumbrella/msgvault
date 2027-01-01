package peopleask_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/peopleask"
	"go.kenn.io/msgvault/internal/store"
)

func profile(id int64, name string, fields ...store.AskField) store.AskProfile {
	return store.AskProfile{Summary: store.DirectoryPersonSummary{ID: id, DisplayName: &name}, Names: []string{name}, Fields: fields}
}

func field(kind, text string) store.AskField {
	return store.AskField{Field: kind, Label: kind, Text: text}
}

func ids(a peopleask.Answer) []int64 {
	var got []int64
	for _, r := range a.Results {
		got = append(got, r.Person.ID)
	}
	return got
}

type askCase struct {
	question string
	want     []int64
}

func checkAnswers(t *testing.T, people []store.AskProfile, cases []askCase) {
	t.Helper()
	for _, tc := range cases {
		assert.Equal(t, tc.want, ids(peopleask.Ask(tc.question, people, time.Time{}, nil)), tc.question)
	}
}

func TestAskPlaces(t *testing.T) {
	t.Parallel()
	var profiles []store.AskProfile
	for i, place := range []string{"Toronto, ON", "Toronto, Ontario", "New York", "York", "Paris, France", "Paris, Texas, USA", "São Paulo, Brazil", "São Paulo, Brazil",
		"Lisbon, Portugal", "1100-048 Lisbon, Portugal", "Austin, TX 78701", "District 9", "Ottawa K1A 0B1"} {
		profiles = append(profiles, profile(int64(i+1), "Example", field("place", place)))
	}
	profiles[1].Fields = append(profiles[1].Fields, field("note", "Great show"))
	profiles = append(profiles, profile(14, "Pat", field("category", "Paris"), field("note", "Lisbon office"), field("place", "D.C.")))
	checkAnswers(t, profiles, []askCase{
		{"in Lisbon", []int64{9, 10}},
		{"in\u00a0Lisbon", []int64{9, 10}},
		{"in Lisbon, Portugal", []int64{9, 10}},
		{"place:TX", []int64{11}},
		{"place:District", nil},
		{"place:Ottawa", []int64{13}},
		{"Who lives in Paris?", []int64{5, 6}},
		{"Who is in category Paris?", []int64{14}},
		{"near Paris", []int64{5, 6}},
		{"place:D.C.", []int64{14}},
		{"in Paris", []int64{14, 5, 6}},
		{"Who is in Lisbon office?", []int64{14}},
		{"in Toronto", []int64{1, 2}},
		{"Who do I know in York?", []int64{4}},
		{"Who lives near New York?", []int64{3}},
		{"Who do I know in Paris, Texas?", []int64{6}},
		{`place:"Paris"`, []int64{5, 6}},
		{`place:"New  York"`, []int64{3}},
		{"from Texas", []int64{6}},
		{"in Ontario", []int64{2}},
	})
	assert.Equal(t, []int64{3}, ids(peopleask.Ask("Who do I know in York?", profiles[:3], time.Time{}, nil)))
	on := peopleask.Ask("place:ON", profiles, time.Time{}, nil)
	require.Len(t, on.Results, 1)
	assert.Equal(t, []peopleask.Segment{{Text: "Toronto, "}, {Text: "ON", Match: true}}, on.Results[0].Matched[0].Segments)
	a := peopleask.Ask("Who is based in sao paulo?", profiles, time.Time{}, nil)
	require.Len(t, a.Results, 2)
	for i, spelling := range []string{"São Paulo", "São Paulo"} {
		require.Len(t, a.Results[i].Matched, 1)
		assert.Equal(t, []peopleask.Segment{{Text: spelling, Match: true}, {Text: ", Brazil"}}, a.Results[i].Matched[0].Segments)
	}
	for _, question := range []string{
		"I'm going to Toronto. Who do I know there?",
		"I’m going to Toronto. Who do I know there?",
		"I'm going to Toronto next week. Who do I know there?",
		"Can you show me everyone in Toronto?",
	} {
		a := peopleask.Ask(question, profiles, time.Time{}, nil)
		assert.Equal(t, []int64{1, 2}, ids(a), question)
		assert.Equal(t, []peopleask.Facet{{Kind: "place", Value: "Toronto"}}, a.Understood)
	}
	// The full postcode must still match even when it can be trimmed from a place.
	postal := peopleask.Ask("in M5V 1A1", []store.AskProfile{profile(15, "Sam", field("place", "Toronto, ON, Canada, M5V 1A1"))}, time.Time{}, nil)
	require.Len(t, postal.Results, 1)
	require.Len(t, postal.Results[0].Matched, 1)
	assert.Contains(t, postal.Results[0].Matched[0].Segments, peopleask.Segment{Text: "M5V 1A1", Match: true})
}

func TestAskWordsAndNames(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Rolf Example", field("note", "natural light photography"), field("category", "Friends")),
		profile(2, "Lee Example", field("note", "Meets golfers and enjoys climbing"), field("title", "Natural"), field("category", "Wine")),
		profile(3, "李小明", field("note", "Natural wine"), field("note", "Vegetarian")),
		profile(4, "Bo", field("attribute", "Rolf Example"), field("note", "Jon Smith met Anne-Marie on 2019-03-04")),
		profile(5, "Jonathan Smith"),
		profile(6, "Anne-Marie", field("category", "wine club"), field("note", "Who has no email?")),
	}
	checkAnswers(t, people, []askCase{
		{"Which of my friends are vegetarian?", []int64{3}},
		{"friends", []int64{1}},
		{"Who climbs?", []int64{2}},
		{"golf", []int64{2, 1}},
		{"Jon Smith", []int64{5, 4}},
		{`"Who has no email?"`, []int64{6}},
		{`category:"wine club`, []int64{6}},
		{"Who is Anne-Marie?", []int64{6}},
		{"2019-03-04", []int64{4}},
		{"Who loves natural wine?", []int64{2, 3}},
		{`“natural wine”`, []int64{3}},
		{`"natural wine" golf`, []int64{3}},
		{"natural hiking", []int64{2, 1, 3}},
		{"小明", []int64{3}},
		{"Bo", []int64{4}},
		{"Who is Rolf Example?", []int64{1}},
		{"Who climbs in Wine?", []int64{2}},
		{"category:Wine place:Lisbon", nil},
		{"photograph", []int64{1}},
	})
	for _, question := range []string{"Jonathon Smith", "Who is Jonathon Smith?"} {
		a := peopleask.Ask(question, people, time.Time{}, nil)
		require.Equal(t, []int64{5}, ids(a), question)
		assert.True(t, a.Results[0].Approximate)
		assert.Equal(t, []peopleask.MatchedField{{Field: "name", Label: "Name", Segments: []peopleask.Segment{{Text: "Jonathan Smith", Match: true}}}}, a.Results[0].Matched)
	}
}

func TestAskNarrow(t *testing.T) {
	t.Parallel()
	people := make([]store.AskProfile, 31)
	for i := range people {
		people[i] = profile(int64(i+1), fmt.Sprintf("Example %02d", i),
			field("place", fmt.Sprintf("City %d, Region %d, Country", i%4, i%2)),
			field("organization", fmt.Sprintf("Company %d", i%3)),
			field("category", fmt.Sprintf("Group %d", i%2)),
			field("note", `Friends climbing a 12" wall`))
	}
	for _, question := range []string{"Who climbs?", "Who is missing an email address?", `Who climbs "`, `12" wall`} {
		a := peopleask.Ask(question, people, time.Time{}, nil)
		assert.Equal(t, 31, a.Total)
		assert.Len(t, a.Results, 30)
		require.Len(t, a.Narrow, 6)
		assert.Equal(t, 16, a.Narrow[0].Count)
		checkOptions(t, people, a)
	}
	for _, question := range []string{"friends", strings.Repeat("a ", 246) + "climb"} {
		a := peopleask.Ask(question, people, time.Time{}, nil)
		assert.Equal(t, 31, a.Total)
		assert.Empty(t, a.Narrow)
	}
}

func checkOptions(t *testing.T, people []store.AskProfile, a peopleask.Answer) {
	t.Helper()
	var groups [][]int64
	for _, o := range a.Narrow {
		b := peopleask.Ask(o.Question, people, time.Time{}, nil)
		assert.Equal(t, o.Count, b.Total, o.Question)
		assert.NotContains(t, groups, ids(b))
		groups = append(groups, ids(b))
		assert.Equal(t, a.General, b.General)
		assert.Contains(t, b.Understood, o.Facet)
	}
}

func TestAskGeneralQuestions(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.AddDate(0, -3, 0)
	people := []store.AskProfile{profile(1, "A", field("category", "Over")), profile(2, "B"), profile(3, "C", field("place", "Lisbon"))}
	people[0].Summary.LastContactAt = &cutoff
	people[1].Summary.LastContactAt = new(cutoff.Add(-time.Second))
	people[0].Summary.Cadence = store.DirectoryCadence{FrequencyDays: new(int64(21)), Status: store.CadenceOverdue}
	people[0].Emails = []string{"a@example.org"}
	people[1].Phones = []string{"+12025550123"}
	for _, tc := range []struct {
		question, general string
		want              []int64
	}{
		{"Who haven't I contacted in over 3 months?", "not_contacted_3_months", []int64{2, 3}},
		{"Who haven’t I contacted in over 3 months?", "not_contacted_3_months", []int64{2, 3}},
		{"Who am I overdue to contact?", "overdue", []int64{1}},
		{"Who am I keeping in touch with?", "keeping_in_touch", []int64{1}},
		{"Who am I not keeping in touch with?", "not_keeping_in_touch", []int64{2, 3}},
		{"Who is missing an email address?", "missing_email", []int64{2, 3}},
		{"Who has no email?", "missing_email", []int64{2, 3}},
		{"Who is missing a phone number?", "missing_phone", []int64{1, 3}},
		{"Who has no phone number?", "missing_phone", []int64{1, 3}},
		{"Who is missing a location?", "missing_place", []int64{1, 2}},
	} {
		a := peopleask.Ask(tc.question, people, now, nil)
		assert.Equal(t, tc.general, a.General, tc.question)
		assert.Empty(t, a.Understood, tc.question)
		assert.Equal(t, tc.want, ids(a), tc.question)
	}
}

func TestAskKnownFilters(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Alex", field("place", "Lisbon"), field("organization", "Acme Inc.")),
		profile(2, "Pat", field("place", "Lisbon"), field("note", "Met Alex at Acme Inc.")),
		profile(3, "Lee", field("organization", "Acme"), field("category", "Book club")),
		profile(4, "Sam", field("organization", "Café North")),
		profile(5, "Jon", field("organization", "Northwind"), field("category", "Wine club")),
	}
	checkAnswers(t, people, []askCase{
		{"Who loves golf in Lisbon?", []int64{1, 2}},
		{"Who do I know place:Lisbon?", []int64{1, 2}},
		{"place:Lisbon, please", []int64{1, 2}},
		{"Who have I met in Lisbon?", []int64{2, 1}},
		{"Show me everyone in Lisbon", []int64{1, 2}},
		{"Who is Alex in Lisbon?", []int64{1, 2}},
		{`"met" in Lisbon`, []int64{2}},
		{"Who works at Acme Inc.?", []int64{1}},
		{"org:Acme", []int64{3}},
		{"company:Acme", []int64{3}},
		{`tag:"book club"`, []int64{3}},
		{`organization:"CAFE   North"`, []int64{4}},
		{"Who works at cafe north?", []int64{4}},
		{"Who currently works at Northwind?", []int64{5}},
		{"Who is in Wine club?", []int64{5}},
	})
}

func TestAskPhone(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Alex"), profile(2, "Sam"), profile(3, "Lee"),
		profile(4, "Pat", field("note", "Call 555-0123"), field("place", "Austin, TX 78701-1234")),
		profile(5, "Jo", field("attribute", "+1 (303) 555 0123")),
	}
	people[0].Phones = []string{"+15123456789", "+12025550123"}
	people[1].Phones = []string{"+4915123456789"}
	people[2].Phones = []string{"+12020000123"}
	checkAnswers(t, people, []askCase{
		{"+15123456789", []int64{1}},
		{"0015123456789", []int64{1}},
		{"0000123", []int64{3}},
		{"555-0123", []int64{1, 5}},
		{"555-0123?", []int64{1, 5}},
		{"78701-1234", []int64{4}},
		{`"555-0123"`, []int64{4}},
	})
	a := peopleask.Ask("(202) 555-0123", people, time.Time{}, nil)
	require.Equal(t, []int64{1}, ids(a))
	assert.Equal(t, []peopleask.MatchedField{{Field: "phone", Label: "Phone", Segments: []peopleask.Segment{{Text: "+12025550123", Match: true}}}}, a.Results[0].Matched)
}

func emailProfiles() []store.AskProfile {
	ana := profile(1, "Ana")
	ana.Emails = []string{"ana@example.org"}
	joana := profile(2, "Joana", field("note", "Write to guest@example.net"))
	joana.Emails = []string{"joana@example.org"}
	return []store.AskProfile{ana, joana}
}

func TestAskEmail(t *testing.T) {
	t.Parallel()
	checkAnswers(t, emailProfiles(), []askCase{
		{"guest@example.net", []int64{2}}, {"guest@example.net?", []int64{2}},
		{"ana@example.org", []int64{1}}, {"ana@example.org?", []int64{1}},
		{"example.org", []int64{1, 2}},
	})
	assert.Equal(t, []int64{3, 1, 2}, ids(peopleask.Ask("example.org", append(emailProfiles(), profile(3, "Example Org")), time.Time{}, nil)))
	writer := profile(3, "Writer")
	writer.Emails = []string{"writer@example.org"}
	jon := profile(4, "Jon")
	jon.Emails = []string{"jon@example.com"}
	for _, tc := range []struct {
		question, marked string
		id               int64
	}{
		{"writer@example.org", "writer@example.org", 3},
		{"EXAMPLE.ORG", "example.org", 3},
		{"JON@example.com", "jon@example.com", 4},
	} {
		a := peopleask.Ask(tc.question, []store.AskProfile{writer, jon}, time.Time{}, nil)
		require.Equal(t, []int64{tc.id}, ids(a), tc.question)
		require.Len(t, a.Results[0].Matched, 1)
		m := a.Results[0].Matched[0]
		assert.Equal(t, "email", m.Field)
		assert.Equal(t, "Email", m.Label)
		assert.Contains(t, m.Segments, peopleask.Segment{Text: tc.marked, Match: true})
	}
}

func TestAskMatchedFields(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{profile(1, "Alex",
		field("note", "Wine"), field("category", "Wine"), field("title", "Wine"),
		field("organization", "Wine"), field("organization", "Wine"), field("place", "Lisbon"))}
	a := peopleask.Ask("wine place:Lisbon", people, time.Time{}, nil)
	require.Len(t, a.Results, 1)
	fields := a.Results[0].Matched
	require.Len(t, fields, 3)
	assert.Equal(t, []string{"place", "organization", "title"}, []string{fields[0].Field, fields[1].Field, fields[2].Field})
}

func TestAskExcerpt(t *testing.T) {
	t.Parallel()
	note := strings.Repeat("é", 25) + " winery " + strings.Repeat("界", 100) + " wine"
	people := []store.AskProfile{profile(1, "Alex", field("note", note))}
	a := peopleask.Ask("wine", people, time.Time{}, nil)
	require.Len(t, a.Results, 1)
	require.Len(t, a.Results[0].Matched, 1)
	assert.Equal(t, []peopleask.Segment{
		{Text: "…"}, {Text: strings.Repeat("é", 19) + " "},
		{Text: "winery", Match: true},
		{Text: " " + strings.Repeat("界", 83)}, {Text: "…"},
	}, a.Results[0].Matched[0].Segments)
}

func TestAskMeaning(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Bo", field("place", "Lisbon"), field("note", "Expert skier")),
		profile(2, "Ana", field("place", "Lisbon"), field("attribute", "Grows her own vegetables")),
		profile(3, "Pat", field("place", "Porto")),
	}
	for _, tc := range []struct {
		question               string
		eligible, ranked, want []int64
		limit                  int
	}{
		{"Who loves gardening?", []int64{1, 2, 3}, []int64{2, 1}, []int64{2, 1}, 30},
		{"Who loves node.js?", []int64{1, 2, 3}, []int64{2, 1}, []int64{2, 1}, 30},
		{"Who loves gardening in Lisbon?", []int64{1, 2}, []int64{2}, []int64{2, 1}, 30},
		{"gardening place:Lisbon", []int64{1, 2}, []int64{2}, []int64{2}, 30},
		{"Who is a finance expert?", []int64{2, 3}, []int64{3, 2}, []int64{1, 3, 2}, 29},
	} {
		t.Run(tc.question, func(t *testing.T) {
			a := peopleask.Ask(tc.question, people, time.Time{}, func(ids []int64, limit int) ([]int64, peopleask.LaneState) {
				assert.Equal(t, tc.eligible, ids)
				assert.Equal(t, tc.limit, limit)
				return tc.ranked, ""
			})
			assert.Nil(t, a.Lanes)
			require.Equal(t, tc.want, ids(a))
			assert.Equal(t, len(tc.want), a.Total)
			for _, r := range a.Results {
				assert.Equal(t, slices.Contains(tc.ranked, r.Person.ID), r.SimilarMeaning)
				if strings.Contains(tc.question, "Lisbon") {
					require.Len(t, r.Matched, 1)
					assert.Equal(t, "place", r.Matched[0].Field)
				}
			}
		})
	}
	for _, state := range []peopleask.LaneState{peopleask.Off, peopleask.Unavailable} {
		const question = "finance expert"
		want := peopleask.Ask(question, people, time.Time{}, nil)
		want.Lanes = &peopleask.Lanes{Meaning: state}
		assert.Equal(t, want, peopleask.Ask(question, people, time.Time{}, func([]int64, int) ([]int64, peopleask.LaneState) {
			return nil, state
		}))
	}
	skip := func([]int64, int) ([]int64, peopleask.LaneState) {
		assert.Fail(t, "unexpected search by meaning")
		return nil, ""
	}
	assert.Empty(t, peopleask.Ask("in\u00a0Lisbon", people[2:], time.Time{}, skip).Results)
	for _, text := range []string{"expert skier", "expert in Lisbon", "Ana", "Who has no email?", "pat@example.org",
		"+12025550123", "example.org", "friends", "Who do I know in Lisbon?", `"gardening" place:Lisbon`, "gardening place:Paris",
		"Who do I know in Tokyo?", "Who loves gardening in Tokyo?", "Who lives in tokyo and gardens?",
		"Who do I know in tokyo?", "gardening in 東京", "Who do I know at Globex?", "Who is tagged investors?",
		"Who is interested in gardening?", "Who works in finance?", "Who in Lisbon works at Globex?",
		"Who is near tokyo?", "Who is around tokyo?", "Who is going to tokyo?", "Who is based in tokyo?",
		"Who is from Tokyo?", "Who is from the Hague?", "Who is in the Lisbon area?", "expert in Tokyo",
	} {
		assert.Equal(t, peopleask.Ask(text, people, time.Time{}, nil), peopleask.Ask(text, people, time.Time{}, skip), text)
	}

	var many []store.AskProfile
	for i := range 31 {
		many = append(many, profile(int64(i+1), "Alex", field("place", "Lisbon"), field("category", fmt.Sprintf("Group %d", i%2))))
	}
	const question = "gardening in Lisbon"
	local := peopleask.Ask(question, many, time.Time{}, nil)
	a := peopleask.Ask(question, many, time.Time{}, func(ids []int64, limit int) ([]int64, peopleask.LaneState) {
		assert.Len(t, ids, 31)
		assert.Equal(t, 30, limit)
		return []int64{31}, ""
	})
	require.Len(t, a.Results, 30)
	assert.Equal(t, int64(31), a.Results[0].Person.ID)
	assert.Equal(t, 31, a.Total)
	require.NotEmpty(t, local.Narrow)
	assert.Equal(t, local.Narrow, a.Narrow)
	peopleask.Ask("Alex gardening", append(many, people...), time.Time{}, skip)
}
