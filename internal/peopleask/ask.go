package peopleask

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

const ResultLimit = 30

type LaneState string

const (
	Off         LaneState = "off"
	Unavailable LaneState = "unavailable"
)

type Lanes struct {
	Meaning LaneState `json:"meaning" enum:"off,unavailable" doc:"Off means semantic people search is disabled or lacks consent. Unavailable means it could not run. Both leave the local results unchanged."`
}

type Answer struct {
	Lanes      *Lanes   `json:"lanes,omitempty" doc:"Omitted when search by meaning succeeded or was unnecessary."`
	Question   string   `json:"question"`
	Understood []Facet  `json:"understood,omitempty"`
	General    string   `json:"general,omitempty" doc:"For contact and missing-detail questions, the rule each person meets. Check cadence and last_contact_at on the person for contact history."`
	Total      int      `json:"total" doc:"Number of people who matched, including those beyond the first 30."`
	Results    []Result `json:"results" nullable:"false"`
	Narrow     []Option `json:"narrow,omitempty"`
}

type Result struct {
	SimilarMeaning bool                         `json:"similar_meaning,omitzero" doc:"Ranked by similarity to the question without a word match. Even the closest profiles may be weak matches."`
	Person         store.DirectoryPersonSummary `json:"person"`
	Approximate    bool                         `json:"approximate" doc:"At least one word of the name is spelled slightly differently from the question."`
	Matched        []MatchedField               `json:"matched,omitempty"`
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
	noWords
)

// Ask preserves the Directory's name order within equal ranks.
func Ask(text string, profiles []store.AskProfile, now time.Time, meaning func(personIDs []int64, limit int) ([]int64, LaneState)) Answer {
	q := parse(text, profiles)
	a := Answer{Question: text, Understood: q.filters, General: q.general, Results: []Result{}}
	var matches, others []candidate
	loneDomain := q.isDomain() && !strings.Contains(q.name, " ")
	tryMeaning := meaning != nil && len(q.terms) > 0 && !q.usesRequestWords() &&
		!loneDomain && !q.unresolvedPlace && q.phrases == 0
	best := someWords
	for i := range profiles {
		c, ok := q.evaluate(&profiles[i], now)
		if !ok {
			continue
		}
		switch c.tier {
		case exactName, allWords:
			tryMeaning = false
		case noWords:
			if tryMeaning || q.plainFilter {
				others = append(others, c)
			}
			continue
		}
		if q.plainFilter {
			c.tier = allWords
		}
		if c.tier > best {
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
	if tryMeaning && len(matches) < ResultLimit && len(others) > 0 {
		ids := make([]int64, len(others))
		byID := make(map[int64]*candidate, len(others))
		for i := range others {
			ids[i] = others[i].result.Person.ID
			byID[ids[i]] = &others[i]
		}
		ranked, state := meaning(ids, ResultLimit-len(matches))
		if state != "" {
			a.Lanes = &Lanes{Meaning: state}
		}
		for _, id := range ranked {
			if c := byID[id]; c != nil && !c.result.SimilarMeaning {
				c.result.SimilarMeaning = true
				matches = append(matches, *c)
			}
		}
	}
	if q.plainFilter {
		for _, c := range others {
			if !c.result.SimilarMeaning {
				matches = append(matches, c)
			}
		}
	}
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
		var hits []span
		for i, forms := range q.terms {
			for _, form := range forms {
				ranges := find(f.Text, form, i >= q.phrases)
				if len(ranges) > 0 {
					found[i] = true
					hits = append(hits, ranges...)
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
		if len(q.terms) == 0 {
			return c, len(q.filters) > 0
		}
		c.tier = noWords
		return c, true
	}
	slices.SortStableFunc(evidence, func(a, b MatchedField) int {
		return cmp.Compare(ranks[a.Field], ranks[b.Field])
	})
	c.result.Matched = append(c.result.Matched, evidence...)
	return c, true
}

var ranks = map[string]int{"name": 0, "organization": 1, "title": 2, "category": 3, "place": 4, "related": 5, "website": 5, "chat": 5, "email": 5, "attribute": 5, "note": 6}
