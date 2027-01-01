package peopleask

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"go.kenn.io/msgvault/internal/store"
)

const ResultLimit = 30

type MessageEvidence struct {
	Count     int        `json:"count" doc:"Matching messages this person sent among the messages examined."`
	MessageID int64      `json:"message_id" doc:"ID of the newest matching message from this person."`
	SentAt    *time.Time `json:"sent_at,omitempty" doc:"Message date, when known."`
	Subject   string     `json:"subject,omitempty"`
}

type Lanes struct {
	Messages string `json:"messages,omitempty" enum:"partial,unavailable" doc:"Partial means more than 2,000 messages matched or search fell back to subjects and snippets. People or counts may be missing. Unavailable means message search failed."`
}

type Writer struct {
	PersonID int64
	Evidence MessageEvidence
}

type MessageSearch func(context.Context, []string) ([]Writer, *Lanes)

type Answer struct {
	MessageTerms []string `json:"message_terms,omitempty" doc:"Words and phrases sent to local message search. Each must match in the same message."`
	Lanes        *Lanes   `json:"lanes,omitempty"`
	Question     string   `json:"question"`
	Understood   []Facet  `json:"understood,omitempty"`
	General      string   `json:"general,omitempty" doc:"For contact and missing-detail questions, the rule each person meets. Check cadence and last_contact_at on the person for contact history."`
	Total        int      `json:"total" doc:"Number of people who matched, including those beyond the first 30."`
	Results      []Result `json:"results" nullable:"false"`
	Narrow       []Option `json:"narrow,omitempty"`
}

type Result struct {
	Messages    *MessageEvidence             `json:"messages,omitempty"`
	Person      store.DirectoryPersonSummary `json:"person"`
	Approximate bool                         `json:"approximate" doc:"At least one word of the name is spelled slightly differently from the question."`
	Matched     []MatchedField               `json:"matched,omitempty"`
}

type candidate struct {
	result            Result
	profile           *store.AskProfile
	tier, count, rank int
	order             int
}

const (
	exactName = iota
	allWords
	someWords
	noMatch
)

// Ask preserves the Directory's name order within equal ranks.
func Ask(ctx context.Context, text string, profiles []store.AskProfile, now time.Time, search MessageSearch) Answer {
	q := parse(text, profiles)
	a := Answer{Question: text, Understood: q.filters, General: q.general, Results: []Result{}}
	var matches []candidate
	best := someWords
	domainMatched := false
	for i := range profiles {
		c, ok := q.evaluate(&profiles[i], now)
		if !ok {
			continue
		}
		if q.isDomain() && c.tier <= allWords && c.count > 0 {
			domainMatched = true
		}
		// A plain filter keeps partial profiles even alongside complete matches.
		if !q.plainFilter {
			best = min(best, c.tier)
		}
		matches = append(matches, c)
	}
	if search != nil && len(matches) > 0 && !domainMatched {
		a.MessageTerms = q.messageTerms(text, profiles)
		if len(a.MessageTerms) > 0 {
			var writers []Writer
			writers, a.Lanes = search(ctx, a.MessageTerms)
			if len(writers) > 0 {
				q.mergeWriters(matches, writers)
			}
		}
	}
	matches = slices.DeleteFunc(matches, func(c candidate) bool {
		return c.tier > best && c.result.Messages == nil
	})
	slices.SortStableFunc(matches, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.order, b.order), cmp.Compare(b.count, a.count), cmp.Compare(a.rank, b.rank))
	})
	a.Total = len(matches)
	for _, c := range matches[:min(ResultLimit, a.Total)] {
		c.result.Matched = distinctMatches(c.result.Matched)
		a.Results = append(a.Results, c.result)
	}
	if a.Total > ResultLimit && !q.usesRequestWords() {
		a.Narrow = narrow(text, matches, best)
	}
	return a
}

func (q *question) mergeWriters(matches []candidate, writers []Writer) {
	byID := make(map[int64]int, len(writers))
	for i, w := range writers {
		byID[w.PersonID] = i
	}
	for i := range matches {
		c := &matches[i]
		j, wrote := byID[c.profile.Summary.ID]
		if wrote {
			c.result.Messages = &writers[j].Evidence
		}
		// Keep name and complete word matches first, then writers in rank order.
		if c.count == len(q.terms) || c.result.Approximate {
			continue
		}
		c.order = len(writers) + 1
		if wrote {
			c.order = j + 1
		}
	}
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

// evaluate returns false only when a filter rules the person out.
// A noMatch profile can still match through messages.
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
		c.tier = noMatch
		return c, true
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
		if !q.plainFilter && (len(q.terms) > 0 || len(q.filters) == 0) {
			c.tier = noMatch
		}
		return c, true
	}
	slices.SortStableFunc(evidence, func(a, b MatchedField) int {
		return cmp.Compare(ranks[a.Field], ranks[b.Field])
	})
	c.result.Matched = append(c.result.Matched, evidence...)
	return c, true
}

var ranks = map[string]int{"name": 0, "organization": 1, "title": 2, "category": 3, "place": 4, "related": 5, "website": 5, "chat": 5, "email": 5, "attribute": 5, "note": 6}
