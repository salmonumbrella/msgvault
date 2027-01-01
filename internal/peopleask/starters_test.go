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

func TestStarters(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	city := func(name, region string) store.AskField {
		return store.AskField{Field: "place", City: name, Text: name + ", " + region}
	}
	a := profile(1, "Alex", city("Lisbon", "Portugal"), field("organization", "Northwind"), field("category", "Book club"))
	a.Summary.LastContactAt = &now
	a.Summary.Cadence = store.DirectoryCadence{FrequencyDays: new(int64(21)), Status: store.CadenceOverdue}
	a.Emails = []string{"alex@example.org"}
	a.Phones = []string{"+12025550123"}
	b := profile(2, "Ben", city("1100-048 Lisbon", "Portugal"), field("organization", "NORTHWIND"), field("category", "Book club"))
	c := profile(3, "Casey")
	shared := []askCase{
		{"Who do I know in Lisbon?", []int64{1, 2}},
		{"Who works at Northwind?", []int64{1, 2}},
		{"Who is tagged Book club?", []int64{1, 2}},
	}
	long := strings.Repeat("界", 40)
	for _, tc := range []struct {
		name     string
		profiles []store.AskProfile
		want     []askCase
	}{
		{"empty", nil, nil},
		{"localities with digits", []store.AskProfile{
			profile(1, "A", city("Amsterdam 1012 AB", "Netherlands")),
			profile(2, "B", city("1100-048 Lisbon", "Portugal")),
			profile(3, "C", city("12", "Portugal")),
			profile(4, "D", city("District ９", "Netherlands")),
		}, nil},
		{"all kinds", []store.AskProfile{a, b, c}, append(shared,
			askCase{"Who haven't I contacted in over 3 months?", []int64{2, 3}},
			askCase{"Who am I overdue to contact?", []int64{1}},
			askCase{"Who am I keeping in touch with?", []int64{1}},
			askCase{"Who am I not keeping in touch with?", []int64{2, 3}},
			askCase{"Who is missing an email address?", []int64{2, 3}},
			askCase{"Who is missing a phone number?", []int64{2, 3}},
			askCase{"Who is missing a location?", []int64{3}})},
		{"ambiguous category and shared region", []store.AskProfile{
			profile(1, "A", city("Paris", "York"), city("Road Town", "BVI"), field("category", "Paris")),
			profile(2, "B", city("York", "UK")),
		}, []askCase{
			{"Who do I know in York?", []int64{1, 2}},
			{"Who do I know in Road Town?", []int64{1}},
			{"Who is tagged Paris?", []int64{1}},
		}},
		{"length", []store.AskProfile{
			profile(1, "A", field("category", long), field("category", long+"a")),
		}, []askCase{{"Who is tagged " + long + "?", []int64{1}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := peopleask.Starters(tc.profiles, now)
			require.NotNil(t, got)
			require.Len(t, got, len(tc.want), got)
			for i, want := range tc.want {
				assert.Equal(t, want.question, got[i].Text)
				answer := peopleask.Ask(got[i].Text, tc.profiles, now)
				assert.Equal(t, want.want, ids(answer), got[i].Text)
				if got[i].Kind == "general" {
					assert.NotEmpty(t, answer.General)
				} else {
					require.Len(t, answer.Understood, 1)
					assert.Equal(t, got[i].Kind, answer.Understood[0].Kind)
				}
			}
		})
	}
}

func TestStarterLimits(t *testing.T) {
	t.Parallel()
	now := time.Time{}
	many := []store.AskProfile{
		profile(1, "A", field("place", "Lisbon, Portugal"), field("category", "Shared")),
		profile(2, "B", store.AskField{Field: "place", City: "Lisbon", Text: "Lisbon, Portugal"}, field("category", "shared")),
		profile(3, "C", store.AskField{Field: "place", City: "Porto", Text: "Porto, Portugal"},
			store.AskField{Field: "place", Label: "Work location", Text: "Porto"}),
	}
	for i := 4; i <= 10; i++ {
		many = append(many, profile(int64(i), "Other"))
	}
	lisbon := peopleask.Starter{Text: "Who do I know in Lisbon?", Kind: "place"}
	porto := peopleask.Starter{Text: "Who do I know in Porto?", Kind: "place"}
	shared := peopleask.Starter{Text: "Who is tagged Shared?", Kind: "category"}
	missing := peopleask.Starter{Text: "Who is missing a location?", Kind: "general"}
	assert.Equal(t, []peopleask.Starter{lisbon, porto, shared, missing}, peopleask.Starters(many[:9], now))
	assert.Equal(t, []peopleask.Starter{lisbon, shared, missing}, peopleask.Starters(many, now))
	var tags []store.AskField
	for i := range 11 {
		tags = append(tags, field("category", fmt.Sprintf("Tag %02d", i)))
	}
	assert.Len(t, peopleask.Starters([]store.AskProfile{profile(1, "A", tags...)}, now), 10)
}
