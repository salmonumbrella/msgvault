package peopleask

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/store"
)

type Starter struct {
	Text string `json:"text"`
	Kind string `json:"kind" enum:"place,organization,category,general"`
}

type StartersResponse struct {
	Questions []Starter `json:"questions" nullable:"false"`
}

var generalStarters = []string{
	"Who haven't I contacted in over 3 months?",
	"Who am I overdue to contact?",
	"Who am I keeping in touch with?",
	"Who am I not keeping in touch with?",
	"Who is missing an email address?",
	"Who is missing a phone number?",
	"Who is missing a location?",
}

func Starters(profiles []store.AskProfile, now time.Time) []Starter {
	out := []Starter{}
	index := knownValues{profiles: profiles}
	index.build()
	groups := index.starterGroups()
	for _, template := range []struct{ kind, prefix string }{
		{"place", "Who do I know in "}, {"organization", "Who works at "}, {"category", "Who is tagged "},
	} {
		added := 0
		for _, g := range groups[template.kind] {
			text := template.prefix + g.Value + "?"
			q := index.parse(text)
			if len(q.filters) != 1 || q.filters[0].key() != g.key() || len(q.terms) != 0 || q.general != "" {
				continue
			}
			out = append(out, Starter{text, template.kind})
			added++
			if added == 10 {
				break
			}
		}
	}
	for _, text := range generalStarters {
		rule := generalQuestions[cleanQuestion(text)]
		count := 0
		for i := range profiles {
			if includes(rule, &profiles[i], now) {
				count++
			}
		}
		if count > 0 && count < len(profiles) {
			out = append(out, Starter{text, "general"})
		}
	}
	return out
}

type starterGroup struct {
	Facet
	holders
}

func (index *knownValues) starterGroups() map[string][]starterGroup {
	values := map[Facet]starterGroup{}
	for i, p := range index.profiles {
		for _, field := range p.Fields {
			f := Facet{field.Field, field.Text}
			switch field.Field {
			case "place":
				f.Value = starterCity(field.City)
			case "organization", "category":
			default:
				continue
			}
			if f.Value == "" || utf8.RuneCountInString(f.Value) > 40 {
				continue
			}
			key := f.key()
			g, ok := values[key]
			if !ok {
				g.Facet = f
			}
			g.holders = g.add(i)
			values[key] = g
		}
	}
	groups := map[string][]starterGroup{}
	for key, g := range values {
		// A city may also match another person's region or street.
		if index.values[key].count != g.count || len(index.profiles) >= 10 && g.count < 2 {
			continue
		}
		groups[g.Kind] = append(groups[g.Kind], g)
	}
	for _, list := range groups {
		slices.SortFunc(list, func(a, b starterGroup) int {
			return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.Value, b.Value))
		})
	}
	return groups
}

// Skip address-like text in free-form Location and work location fields.
var addressPart = regexp.MustCompile(`(?i)[^\pL\pM .’'-]|\b(street|road|avenue|lane|boulevard|building|tower|suite|floor|office|box|rd|ave|blvd|drive|plaza|apartment)\b`)

func starterCity(city string) string {
	city = strings.TrimSpace(city)
	part := trimPostcode(city)
	city = city[part.start:part.end]
	if addressPart.MatchString(city) || strings.HasSuffix(strings.ToLower(city), " st") {
		return ""
	}
	return city
}
