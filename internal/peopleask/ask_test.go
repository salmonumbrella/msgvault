package peopleask_test

import (
	"fmt"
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
	assert.Zero(t, peopleask.Ask("Who do I know in York?", profiles[:3], time.Time{}).Total)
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
		profile(4, "Bo", field("attribute", "Rolf Example")),
	}
	for _, tc := range []struct {
		question string
		want     []int64
	}{
		{"Who climbs?", []int64{2}},
		{"golf", []int64{2}},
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
			field("place", fmt.Sprintf("City %d, Country", i%5)),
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
		for _, o := range a.Narrow {
			b := peopleask.Ask(o.Question, people, time.Time{})
			assert.Equal(t, o.Count, b.Total, o.Question)
			assert.Equal(t, a.General, b.General)
			assert.Contains(t, b.Understood, o.Facet)
		}
	}
}

func TestAskThreeMonths(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cutoff := now.AddDate(0, -3, 0)
	people := []store.AskProfile{profile(1, "A"), profile(2, "B"), profile(3, "C")}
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
	for _, question := range []string{"I'm going to Toronto. Who do I know there?", "I’m going to Toronto. Who do I know there?"} {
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
