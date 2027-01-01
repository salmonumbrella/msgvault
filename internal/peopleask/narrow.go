package peopleask

import (
	"cmp"
	"slices"
	"strings"
	"unicode/utf8"
)

const QuestionLimit = 500

type Option struct {
	Facet    Facet  `json:"facet"`
	Count    int    `json:"count"`
	Question string `json:"question" doc:"Ask this question to filter by this facet. Search by meaning may find additional people marked similar_meaning."`
}

func narrow(text string, matches []candidate) []Option {
	type group struct {
		Option

		people []int
	}
	groups := map[Facet]*group{}
	for i, m := range matches {
		for _, f := range m.profile.Fields {
			for v := range facets(f) {
				key := v.key()
				if strings.ContainsRune(v.Value, '"') {
					continue
				}
				g := groups[key]
				if g == nil {
					g = &group{}
					g.Facet = v
					groups[key] = g
				}
				if len(g.people) == 0 || g.people[len(g.people)-1] != i {
					g.people = append(g.people, i)
				}
			}
		}
	}
	var options []*group
	for _, o := range groups {
		o.Count = len(o.people)
		if o.Count < len(matches) {
			o.Question = o.Facet.Kind + `:"` + o.Facet.Value + `" ` + text
			if utf8.RuneCountInString(o.Question) <= QuestionLimit {
				options = append(options, o)
			}
		}
	}
	slices.SortFunc(options, func(a, b *group) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Question, b.Question))
	})
	var result []Option
	var seen [][]int
	for _, o := range options {
		if slices.ContainsFunc(seen, func(ids []int) bool { return slices.Equal(ids, o.people) }) {
			continue
		}
		seen = append(seen, o.people)
		result = append(result, o.Option)
		if len(result) == 6 {
			break
		}
	}
	return result
}
