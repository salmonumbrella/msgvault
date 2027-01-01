package peopleask_test

import (
	"fmt"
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
		assert.Equal(t, tc.want, ids(peopleask.Ask(tc.question, people, time.Time{})), tc.question)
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
	profiles[8].Fields = append(profiles[8].Fields, field("note", "Going to introduce them to the design team. Visiting, heading out, travelling, traveling, flying."))
	profiles = append(profiles, profile(14, "Pat", field("category", "Paris"), field("note", "Lisbon office"), field("place", "D.C.")))
	checkAnswers(t, profiles, []askCase{
		{"in Lisbon", []int64{9, 10}},
		{"Who told us about Lisbon?", []int64{9, 10, 14}},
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
		{"I'm going to Reykjavik. Who do I know there?", nil},
		{"I'm visiting Austin.", []int64{11}},
		{"I'm heading to Austin.", []int64{11}},
		{"I'm travelling to Austin.", []int64{11}},
		{"I'm traveling to Austin.", []int64{11}},
		{"I'm flying to Austin.", []int64{11}},
		{"Who loves flying?", []int64{9}},
		{"Who do I know in York?", []int64{4}},
		{"Who lives near New York?", []int64{3}},
		{"Who do I know in Paris, Texas?", []int64{6}},
		{`place:"Paris"`, []int64{5, 6}},
		{`place:"New  York"`, []int64{3}},
		{"from Texas", []int64{6}},
		{"in Ontario", []int64{2}},
	})
	assert.Equal(t, []int64{3}, ids(peopleask.Ask("Who do I know in York?", profiles[:3], time.Time{})))
	on := peopleask.Ask("place:ON", profiles, time.Time{})
	require.Len(t, on.Results, 1)
	assert.Equal(t, []peopleask.Segment{{Text: "Toronto, "}, {Text: "ON", Match: true}}, on.Results[0].Matched[0].Segments)
	a := peopleask.Ask("Who is based in sao paulo?", profiles, time.Time{})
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
		a := peopleask.Ask(question, profiles, time.Time{})
		assert.Equal(t, []int64{1, 2}, ids(a), question)
		assert.Equal(t, []peopleask.Facet{{Kind: "place", Value: "Toronto"}}, a.Understood)
	}
	// The full postcode must still match even when it can be trimmed from a place.
	postal := peopleask.Ask("in M5V 1A1", []store.AskProfile{profile(15, "Sam", field("place", "Toronto, ON, Canada, M5V 1A1"))}, time.Time{})
	require.Len(t, postal.Results, 1)
	require.Len(t, postal.Results[0].Matched, 1)
	assert.Contains(t, postal.Results[0].Matched[0].Segments, peopleask.Segment{Text: "M5V 1A1", Match: true})
}

func TestAskWorkedOutPlaces(t *testing.T) {
	t.Parallel()
	place := func(text string) store.AskField {
		return store.AskField{Field: "place", Label: "Place", Text: text, WorkedOut: true}
	}
	people := []store.AskProfile{
		profile(1, "Sam", field("place", "Main Street, USA")),
		profile(2, "Alex", field("place", "Austin, TX"), place("Austin, Texas, United States")),
		profile(3, "Lee", place("Raleigh, North Carolina, United States")),
		profile(4, "Mel", place("Melbourne, Victoria, Australia")),
		profile(5, "Pat", field("organization", "Texas Instruments Inc."), field("note", "Austin")),
	}
	checkAnswers(t, people, []askCase{
		{"in USA", []int64{1, 2, 3}},
		{"in us", []int64{1, 2, 3}},
		{"place:us", []int64{1, 2, 3}},
		{"Who lives near us?", nil},
		{"Who do I know near us.", nil},
		{"Who works for us?", nil},
		{"Who do I know near US?", []int64{1, 2, 3}},
		{"Who works at United Airlines?", nil},
		{"Who is Carol?", nil},
		{"Who is Victoria?", []int64{4}},
		{"Who is at Texas?", []int64{5, 2}},
		{"Who do I know from Texas Instruments?", []int64{5}},
		{"Who do I know in Texas?", []int64{2}},
		{"Who is at Austin?", []int64{2}},
	})
	texans := []store.AskProfile{
		people[1],
		profile(5, "Pat", field("place", "Austin, TX"), place("Austin, Texas, United States"), field("organization", "United Airlines")),
	}
	united := peopleask.Ask("Who in Texas works at United?", texans, time.Time{})
	require.Equal(t, []int64{5, 2}, ids(united))
	require.Len(t, united.Results[1].Matched, 1)
	assert.Equal(t, []peopleask.Segment{
		{Text: "Austin, "}, {Text: "Texas", Match: true}, {Text: ", United States"},
	}, united.Results[1].Matched[0].Segments)
	checkAnswers(t, texans, []askCase{{`"United" Austin`, []int64{5}}})
	checkAnswers(t, []store.AskProfile{
		profile(1, "Ana", field("place", "Lisbon"), place("Lisbon, Lisbon, Portugal")),
		profile(2, "Ben", field("note", "golf")),
		profile(3, "Lee", field("note", "Portugal")),
	}, []askCase{
		{"Who in Portugal loves golf?", []int64{1}},
		{"I'm going to Portugal. Who do I know there?", []int64{1}},
	})
	const country = "the United States of America"
	usa := peopleask.Ask("in "+country, people[:1], time.Time{})
	assert.Equal(t, []int64{1}, ids(usa))
	assert.Equal(t, []peopleask.Facet{{Kind: "place", Value: country}}, usa.Understood)
	for len(people) <= peopleask.ResultLimit {
		people = append(people, profile(int64(len(people)+1), "Example"))
	}
	a := peopleask.Ask("Who is missing an email address?", people, time.Time{})
	require.NotEmpty(t, a.Narrow)
	assert.Equal(t, 3, a.Narrow[0].Count)
	checkOptions(t, people, a)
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
		a := peopleask.Ask(question, people, time.Time{})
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
		a := peopleask.Ask(question, people, time.Time{})
		assert.Equal(t, 31, a.Total)
		assert.Len(t, a.Results, 30)
		require.Len(t, a.Narrow, 6)
		assert.Equal(t, 16, a.Narrow[0].Count)
		checkOptions(t, people, a)
	}
	for _, question := range []string{"friends", strings.Repeat("a ", 246) + "climb"} {
		a := peopleask.Ask(question, people, time.Time{})
		assert.Equal(t, 31, a.Total)
		assert.Empty(t, a.Narrow)
	}
}

func checkOptions(t *testing.T, people []store.AskProfile, a peopleask.Answer) {
	t.Helper()
	var groups [][]int64
	for _, o := range a.Narrow {
		b := peopleask.Ask(o.Question, people, time.Time{})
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
		a := peopleask.Ask(tc.question, people, now)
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
		profile(6, "Kim", field("category", "US Clients")),
		profile(7, "Jo", field("note", "Clients")),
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
		{"Who is tagged us clients?", []int64{6}},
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
	a := peopleask.Ask("(202) 555-0123", people, time.Time{})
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
	assert.Equal(t, []int64{3, 1, 2}, ids(peopleask.Ask("example.org", append(emailProfiles(), profile(3, "Example Org")), time.Time{})))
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
		a := peopleask.Ask(tc.question, []store.AskProfile{writer, jon}, time.Time{})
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
	a := peopleask.Ask("wine place:Lisbon", people, time.Time{})
	require.Len(t, a.Results, 1)
	fields := a.Results[0].Matched
	require.Len(t, fields, 3)
	assert.Equal(t, []string{"place", "organization", "title"}, []string{fields[0].Field, fields[1].Field, fields[2].Field})
}

func TestAskExcerpt(t *testing.T) {
	t.Parallel()
	sf := profile(1, "Sam", field("place", "San Francisco, California, United States"))
	us := peopleask.Ask("Who do I know in United States?", []store.AskProfile{sf}, time.Time{})
	require.Len(t, us.Results, 1)
	require.Len(t, us.Results[0].Matched, 1)
	assert.Equal(t, []peopleask.Segment{
		{Text: "San Francisco, California, "}, {Text: "United States", Match: true},
	}, us.Results[0].Matched[0].Segments)

	note := strings.Repeat("é", 25) + " winery " + strings.Repeat("界", 100) + " wine"
	people := []store.AskProfile{profile(1, "Alex", field("note", note))}
	a := peopleask.Ask("wine", people, time.Time{})
	require.Len(t, a.Results, 1)
	require.Len(t, a.Results[0].Matched, 1)
	assert.Equal(t, []peopleask.Segment{
		{Text: "…"}, {Text: strings.Repeat("é", 19) + " "},
		{Text: "winery", Match: true},
		{Text: " " + strings.Repeat("界", 83)}, {Text: "…"},
	}, a.Results[0].Matched[0].Segments)
}
