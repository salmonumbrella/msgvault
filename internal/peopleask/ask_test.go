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

func TestAskPlaces(t *testing.T) {
	t.Parallel()
	var profiles []store.AskProfile
	for i, place := range []string{"Toronto, ON", "Toronto, Ontario", "New York", "York", "Paris, France", "Paris, Texas, USA", "São Paulo, Brazil", "São Paulo, Brazil"} {
		profiles = append(profiles, profile(int64(i+1), "Example", field("place", place)))
	}
	for _, tc := range []struct {
		text string
		want []int64
	}{
		{"in Toronto", []int64{1, 2}},
		{"Who do I know in York?", []int64{4}},
		{"Who lives near New York?", []int64{3}},
		{"Who do I know in Paris, Texas?", []int64{6}},
		{`place:"Paris"`, []int64{5, 6}},
		{"from Texas", []int64{6}},
		{"in Ontario", []int64{2}},
	} {
		a := peopleask.Ask(tc.text, profiles, time.Time{})
		assert.Equal(t, tc.want, ids(a), tc.text)
	}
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
}

func TestAskWordsAndNames(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Rolf Example", field("note", "natural light photography")),
		profile(2, "Lee Example", field("note", "Meets golfers and enjoys climbing"), field("title", "Natural"), field("category", "Wine")),
		profile(3, "李小明", field("note", "Natural wine")),
		profile(4, "Bo", field("attribute", "Rolf Example"), field("note", "Jon Smith met Anne-Marie on 2019-03-04")),
		profile(5, "Jonathan Smith"),
		profile(6, "Anne-Marie"),
	}
	for _, tc := range []struct {
		question string
		want     []int64
	}{
		{"Who climbs?", []int64{2}},
		{"golf", []int64{2, 1}},
		{"Jon Smith", []int64{4, 5}},
		{"Who is Anne-Marie?", []int64{6}},
		{"2019-03-04", []int64{4}},
		{"Who loves natural wine?", []int64{2, 3}},
		{`“natural wine”`, []int64{3}},
		{`"natural wine" golf`, []int64{3}},
		{"natural hiking", []int64{2, 1, 3}},
		{"小明", []int64{3}},
		{"Bo", []int64{4}},
		{"Who is Rolf Example?", []int64{1}},
		{"Who likes golf in Wine?", []int64{2}},
		{"category:Wine place:Lisbon", nil},
		{"photograph", nil},
	} {
		a := peopleask.Ask(tc.question, people, time.Time{})
		assert.Equal(t, tc.want, ids(a), tc.question)
	}
}

func TestAskNarrow(t *testing.T) {
	t.Parallel()
	var people []store.AskProfile
	for i := range 45 {
		p := profile(int64(i+1), fmt.Sprintf("Example %02d", i),
			field("place", fmt.Sprintf("City %d, Region %d, Country", i%4, i%2)),
			field("organization", fmt.Sprintf("Company %d", i%3)),
			field("category", fmt.Sprintf("Group %d", i%2)),
			field("note", "Climbing"))
		people = append(people, p)
	}
	for _, question := range []string{"Who climbs?", "Who is missing an email address?"} {
		a := peopleask.Ask(question, people, time.Time{})
		assert.Equal(t, 45, a.Total)
		assert.Len(t, a.Results, 30)
		require.Len(t, a.Narrow, 6)
		assert.Equal(t, 23, a.Narrow[0].Count)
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
}

func TestAskThreeMonths(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.AddDate(0, -3, 0)
	people := []store.AskProfile{profile(1, "A", field("category", "Over")), profile(2, "B"), profile(3, "C")}
	people[0].Summary.LastContactAt = &cutoff
	people[1].Summary.LastContactAt = new(cutoff.Add(-time.Second))
	a := peopleask.Ask("Who haven't I contacted in over 3 months?", people, now)
	assert.Equal(t, []int64{2, 3}, ids(a))
}

func TestAskTravelDestination(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Alex", field("place", "Toronto, ON")),
		profile(2, "Sam", field("note", "Going to law school")),
		profile(3, "Pat", field("place", "Toronto, Ontario")),
	}
	for _, question := range []string{
		"I'm going to Toronto. Who do I know there?",
		"I’m going to Toronto. Who do I know there?",
		"I'm going to Toronto next week. Who do I know there?",
		"Can you show me everyone in Toronto?",
	} {
		a := peopleask.Ask(question, people, time.Time{})
		assert.Equal(t, []int64{1, 3}, ids(a), question)
		assert.Equal(t, []peopleask.Facet{{Kind: "place", Value: "Toronto"}}, a.Understood)
	}
}

func TestAskApproximateName(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{profile(1, "Jonathan Smith"), profile(2, "Alex Smith")}
	for _, question := range []string{"Jonathon Smith", "Who is Jonathon Smith?"} {
		a := peopleask.Ask(question, people, time.Time{})
		require.Equal(t, []int64{1}, ids(a), question)
		assert.True(t, a.Results[0].Approximate)
	}
}

func TestAskKnownFilters(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{
		profile(1, "Alex", field("place", "Lisbon"), field("organization", "Acme Inc.")),
		profile(2, "Pat", field("place", "Lisbon"), field("note", "Met Alex at Acme Inc.")),
		profile(3, "Lee", field("organization", "Acme"), field("category", "Book club")),
	}
	for _, tc := range []struct {
		question string
		want     []int64
	}{
		{"Who have I met in Lisbon?", []int64{2, 1}},
		{"Show me everyone in Lisbon", []int64{1, 2}},
		{"Who is Alex in Lisbon?", []int64{1, 2}},
		{`"met" in Lisbon`, []int64{2}},
		{"Who works at Acme Inc.?", []int64{1}},
		{"org:Acme", []int64{3}},
		{"company:Acme", []int64{3}},
		{`tag:"Book club"`, []int64{3}},
	} {
		assert.Equal(t, tc.want, ids(peopleask.Ask(tc.question, people, time.Time{})), tc.question)
	}
}

func TestAskEmail(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{profile(1, "Ana"), profile(2, "Joana")}
	people[0].Emails = []string{"ana@example.org"}
	people[1].Emails = []string{"joana@example.org"}
	assert.Equal(t, []int64{1}, ids(peopleask.Ask("ana@example.org", people, time.Time{})))
	assert.Equal(t, []int64{1, 2}, ids(peopleask.Ask("example.org", people, time.Time{})))
}

func TestAskMatchedFields(t *testing.T) {
	t.Parallel()
	people := []store.AskProfile{profile(1, "Alex",
		field("note", "Wine"), field("category", "Wine"), field("title", "Wine"),
		field("organization", "Wine"), field("place", "Lisbon"))}
	a := peopleask.Ask("wine place:Lisbon", people, time.Time{})
	require.Len(t, a.Results, 1)
	fields := a.Results[0].Matched
	require.Len(t, fields, 3)
	assert.Equal(t, []string{"place", "organization", "title"}, []string{fields[0].Field, fields[1].Field, fields[2].Field})
}

func TestAskExcerpt(t *testing.T) {
	t.Parallel()
	note := strings.Repeat("é", 25) + " wine " + strings.Repeat("界", 100) + " wine"
	people := []store.AskProfile{profile(1, "Alex", field("note", note))}
	a := peopleask.Ask("wine", people, time.Time{})
	require.Len(t, a.Results, 1)
	require.Len(t, a.Results[0].Matched, 1)
	assert.Equal(t, []peopleask.Segment{
		{Text: "…"}, {Text: strings.Repeat("é", 19) + " "},
		{Text: "wine", Match: true},
		{Text: " " + strings.Repeat("界", 85)}, {Text: "…"},
	}, a.Results[0].Matched[0].Segments)
}
