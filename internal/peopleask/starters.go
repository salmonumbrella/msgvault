package peopleask

import (
	"cmp"
	"slices"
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
	for _, q := range generalStarters {
		count := 0
		for i := range profiles {
			if includes(q.rule, &profiles[i], now) {
				count++
			}
		}
		if count > 0 && count < len(profiles) {
			out = append(out, Starter{q.text, "general"})
		}
	}
	return out
}

type starterGroup struct {
	Facet

	count int
}

func (index *knownValues) starterGroups() map[string][]starterGroup {
	groups := map[string][]starterGroup{}
	for key, h := range index.values {
		if h.starter == "" || utf8.RuneCountInString(h.starter) > 40 || len(index.profiles) >= 10 && len(h.people) < 2 {
			continue
		}
		g := starterGroup{Facet{key.Kind, h.starter}, len(h.people)}
		groups[key.Kind] = append(groups[key.Kind], g)
	}
	for _, list := range groups {
		slices.SortFunc(list, func(a, b starterGroup) int {
			return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.Value, b.Value))
		})
	}
	return groups
}
