package peopleask

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

const ResultLimit = 30

type Answer struct {
	Question   string   `json:"question"`
	Understood []Facet  `json:"understood,omitempty"`
	General    string   `json:"general,omitempty" doc:"For contact and missing-detail questions, the rule each person meets. Check cadence and last_contact_at on the person for contact history."`
	Total      int      `json:"total" doc:"Number of people who matched, including those beyond the first 30."`
	Results    []Result `json:"results" nullable:"false"`
	Narrow     []Option `json:"narrow,omitempty"`
}

type Result struct {
	Person      store.DirectoryPersonSummary `json:"person"`
	Approximate bool                         `json:"approximate" doc:"At least one word of the name is spelled slightly differently from the question."`
	Matched     []MatchedField               `json:"matched,omitempty"`
}

type candidate struct {
	result            Result
	profile           *store.AskProfile
	tier, count, rank int
}

const (
	exactName = iota
	allWords
	someWords
)

// Ask preserves the Directory's name order within equal ranks.
func Ask(text string, profiles []store.AskProfile, now time.Time) Answer {
	q := parse(text, profiles)
	a := Answer{Question: text, Understood: q.filters, General: q.general, Results: []Result{}}
	var matches []candidate
	best := someWords
	for i := range profiles {
		c, ok := q.evaluate(&profiles[i], now)
		if q.plainFilter {
			c.tier = allWords
		}
		if !ok || c.tier > best {
			continue
		}
		if c.tier < best {
			matches = nil
			best = c.tier
		}
		matches = append(matches, c)
	}
	slices.SortStableFunc(matches, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(b.count, a.count), cmp.Compare(a.rank, b.rank))
	})
	a.Total = len(matches)
	for _, c := range matches[:min(ResultLimit, a.Total)] {
		c.result.Matched = distinctMatches(c.result.Matched)
		a.Results = append(a.Results, c.result)
	}
	if a.Total > ResultLimit && !q.usesRequestWords() {
		a.Narrow = narrow(text, matches)
	}
	return a
}

func distinctMatches(fields []MatchedField) []MatchedField {
	out := fields[:0]
	seen := make(map[[2]string]bool)
	for _, f := range fields {
		var text strings.Builder
		for _, segment := range f.Segments {
			text.WriteString(segment.Text)
		}
		key := [2]string{f.Label, text.String()}
		if !seen[key] {
			seen[key] = true
			out = append(out, f)
			if len(out) == 3 {
				break
			}
		}
	}
	return out
}

func (q *question) isDomain() bool {
	return len(q.terms) == 1 && strings.Contains(q.terms[0][0], ".")
}

func mentionedPlaces(text string, field store.AskField) []span {
	var places []span
	for v, position := range facets(field) {
		if len(find(text, v.Value, false)) > 0 {
			places = append(places, position)
		}
	}
	return places
}

func (hit span) inside(place span) bool {
	return place.start <= hit.start && hit.end <= place.end
}

func (q *question) evaluate(p *store.AskProfile, now time.Time) (candidate, bool) {
	c := candidate{tier: exactName, result: Result{Person: p.Summary}, profile: p}
	if !includes(q.general, p, now) {
		return c, false
	}
	for _, f := range q.filters {
		m, ok := f.match(p)
		if !ok {
			return c, false
		}
		c.result.Matched = append(c.result.Matched, m)
	}
	if q.general != "" || q.name == "" {
		return c, q.general != "" || len(q.filters) > 0
	}
	var name string
	quality := 3
	if q.matchName && q.phrases == 0 {
		for _, n := range p.Names {
			if k, ok := store.MatchDirectoryName(n, q.name); ok && k < quality {
				name = n
				quality = k
			}
		}
	}
	if quality == 0 || quality == 1 && !q.plainFilter {
		if quality == 1 || q.isDomain() {
			c.tier = allWords
			c.rank = -1
		}
		c.count = len(q.terms)
		c.result.Matched = append(c.result.Matched, whole("name", "Name", name))
		return c, true
	}
	fields := slices.Clip(p.Fields)
	for _, n := range p.Names {
		fields = append(fields, store.AskField{Field: "name", Label: "Name", Text: n})
	}
	found := make([]bool, len(q.terms))
	var evidence []MatchedField
	c.rank = len(ranks)
	// Treat a domain as a literal address substring, while still searching
	// the same text in websites and other profile fields.
	if q.isDomain() {
		domain := Facet{"email", store.DirectoryAddress(q.terms[0][0])}
		if m, ok := domain.match(p); ok {
			found[0] = true
			c.rank = ranks["email"]
			evidence = append(evidence, m)
		}
	}
	for _, f := range fields {
		var places []span
		if f.WorkedOut {
			places = mentionedPlaces(q.name, f)
			if len(places) == 0 {
				continue
			}
		}
		var hits []span
		for i, forms := range q.terms {
			for _, form := range forms {
				for _, hit := range find(f.Text, form, i >= q.phrases) {
					if f.WorkedOut && !slices.ContainsFunc(places, hit.inside) {
						continue
					}
					found[i] = true
					hits = append(hits, hit)
				}
			}
		}
		if len(hits) > 0 {
			c.rank = min(c.rank, ranks[f.Field])
			evidence = append(evidence, mark(f, hits))
		}
	}
	if slices.Contains(found[:q.phrases], false) {
		return c, false
	}
	for _, ok := range found {
		if ok {
			c.count++
		}
	}
	switch {
	case c.count > 0 && c.count == len(found):
		c.tier = allWords
	case name != "":
		c.tier = allWords
		c.rank = quality
		c.count = 0
		c.result.Approximate = quality == 2
		evidence = []MatchedField{whole("name", "Name", name)}
	case c.count > 0:
		c.tier = someWords
	default:
		return c, q.plainFilter || len(q.terms) == 0 && len(q.filters) > 0
	}
	slices.SortStableFunc(evidence, func(a, b MatchedField) int {
		return cmp.Compare(ranks[a.Field], ranks[b.Field])
	})
	c.result.Matched = append(c.result.Matched, evidence...)
	return c, true
}

var ranks = map[string]int{"name": 0, "organization": 1, "title": 2, "category": 3, "place": 4, "related": 5, "website": 5, "chat": 5, "email": 5, "attribute": 5, "note": 6}
