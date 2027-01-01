package peopleask

import (
	"cmp"
	"slices"
	"strings"
)

type Option struct {
	Facet    Facet  `json:"facet"`
	Count    int    `json:"count"`
	Question string `json:"question" doc:"Ask this question to limit the results to this group."`
}

func narrow(text string, matches []candidate) []Option {
	counts := map[Facet]Option{}
	for _, m := range matches {
		seen := map[Facet]bool{}
		for _, f := range m.profile.Fields {
			for v := range facets(f) {
				key := v.key()
				if seen[key] || strings.ContainsAny(v.Value, "\"\r\n") {
					continue
				}
				seen[key] = true
				o := counts[key]
				o.Facet = v
				o.Count++
				counts[key] = o
			}
		}
	}
	var options []Option
	for _, o := range counts {
		if o.Count < len(matches) {
			o.Question = text + " " + o.Facet.Kind + `:"` + o.Facet.Value + `"`
			options = append(options, o)
		}
	}
	slices.SortFunc(options, func(a, b Option) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Question, b.Question))
	})
	return options[:min(6, len(options))]
}
