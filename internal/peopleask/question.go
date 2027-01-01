// Package peopleask answers questions locally from curated profiles.
package peopleask

import (
	"iter"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"go.kenn.io/kit/search/lexical"
	"go.kenn.io/kit/search/textmatch"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textimport"
)

type Facet struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

type question struct {
	filters     []Facet
	plainFilter bool
	general     string
	name        string
	matchName   bool
	terms       [][]string
	phrases     int
}

var generalStarters = []struct{ text, rule string }{
	{"Who haven't I contacted in over 3 months?", "not_contacted_3_months"},
	{"Who am I overdue to contact?", "overdue"},
	{"Who am I keeping in touch with?", "keeping_in_touch"},
	{"Who am I not keeping in touch with?", "not_keeping_in_touch"},
	{"Who is missing an email address?", "missing_email"},
	{"Who is missing a phone number?", "missing_phone"},
	{"Who is missing a location?", "missing_place"},
}

var generalQuestions = func() map[string]string {
	rules := map[string]string{
		"who has no email":        "missing_email",
		"who has no phone number": "missing_phone",
	}
	for _, q := range generalStarters {
		rules[cleanQuestion(q.text)] = q.rule
	}
	return rules
}()

func includes(general string, p *store.AskProfile, now time.Time) bool {
	s := p.Summary
	switch general {
	case "not_contacted_3_months":
		return s.LastContactAt == nil || s.LastContactAt.Before(now.AddDate(0, -3, 0))
	case "overdue":
		return s.Cadence.Status == store.CadenceOverdue
	case "keeping_in_touch":
		return s.Cadence.FrequencyDays != nil
	case "not_keeping_in_touch":
		return s.Cadence.FrequencyDays == nil
	case "missing_email":
		return len(p.Emails) == 0
	case "missing_phone":
		return len(p.Phones) == 0
	case "missing_place":
		return !slices.ContainsFunc(p.Fields, func(f store.AskField) bool { return f.Field == "place" })
	}
	return true
}

var tokens = regexp.MustCompile(`(?i)(place|organization|category|org|company|tag):("[^"]*"?|[^\s"]+)|"[^"]*"|[^\s"]+`)
var localKinds = []string{"place", "organization", "category"}
var placeOnly = []string{"place"}
var after = map[string][]string{
	"in": localKinds, "from": localKinds,
	"near": placeOnly, "around": placeOnly, "going to": placeOnly,
	"visiting": placeOnly, "heading to": placeOnly, "flying to": placeOnly,
	"travelling to": placeOnly, "traveling to": placeOnly,
	"lives in": placeOnly, "live in": placeOnly, "living in": placeOnly, "based in": placeOnly,
	"in category": {"category"}, "tagged": {"category"},
	"at": {"organization", "place"}, "for": {"organization", "place"},
}

func contact(text string) (Facet, bool) {
	if a, err := mail.ParseAddress(text); err == nil && a.Address == text {
		return Facet{"email", store.DirectoryAddress(text)}, true
	}
	if strings.HasPrefix(text, "+") || strings.HasPrefix(text, "00") {
		if phone, err := textimport.NormalizePhone(text); err == nil && textimport.IsE164(phone) {
			return Facet{"phone", phone}, true
		}
	}
	if phone, err := textimport.NormalizePhone("+" + text); err == nil {
		return Facet{"phone", phone[1:]}, true
	}
	return Facet{}, false
}

func (index *knownValues) typed(kind, value string) Facet {
	kind = strings.ToLower(kind)
	switch kind {
	case "org", "company":
		kind = "organization"
	case "tag":
		kind = "category"
	}
	if !strings.HasPrefix(value, `"`) {
		if f, n := index.lookup([]string{value}, []string{kind}); n > 0 {
			return f
		}
	}
	return Facet{kind, strings.Trim(value, `"`)}
}

func parse(text string, profiles []store.AskProfile) question {
	index := knownValues{profiles: profiles}
	return index.parse(text)
}

func (index *knownValues) parse(text string) question {
	var q question
	var words []string
	for _, m := range tokens.FindAllStringSubmatch(lexical.StraightQuotes(text), -1) {
		if m[1] != "" {
			q.filters = append(q.filters, index.typed(m[1], m[2]))
		} else {
			words = append(words, m[0])
		}
	}
	rest := strings.Join(words, " ")
	if !strings.Contains(rest, `"`) {
		bare := strings.TrimRight(rest, "?!.,")
		if f, ok := contact(bare); ok {
			for i := range index.profiles {
				if _, held := f.match(&index.profiles[i]); held {
					q.filters = append(q.filters, f)
					return q
				}
			}
			rest = `"` + bare + `"`
			words = []string{rest}
		}
	}
	clean := cleanQuestion(rest)
	q.general = generalQuestions[clean]
	if q.general != "" {
		return q
	}
	rest = q.extractKnown(words, index)
	if q.plainFilter {
		clean = cleanQuestion(rest)
		q.general = generalQuestions[clean]
	}
	if rest == "" || q.general != "" {
		return q
	}
	q.name = rest
	q.matchName = true
	for word := range strings.FieldsSeq(clean) {
		switch word {
		case "who", "what", "where", "which", "how", "when", "why", "whom":
			q.matchName = false
		}
	}
	if strings.HasPrefix(clean, "who is ") {
		q.matchName = true
		q.name = strings.Join(strings.Fields(rest)[2:], " ")
	}
	natural, err := lexical.Literal().PrepareNatural(rest)
	if err != nil {
		return q
	}
	for _, phrase := range natural.Phrases {
		q.terms = append(q.terms, []string{phrase})
	}
	q.phrases = len(q.terms)
	for _, term := range natural.Words {
		if !slices.ContainsFunc(term.Forms, requestWord) {
			q.terms = append(q.terms, term.Forms)
		}
	}
	if len(q.terms) == 0 && len(q.filters) == 0 {
		for _, term := range natural.Words {
			q.terms = append(q.terms, term.Forms)
		}
	}
	return q
}

// Adding a filter disables the fallback search for request words.
func (q *question) usesRequestWords() bool {
	return q.phrases == 0 && len(q.terms) > 0 && slices.ContainsFunc(q.terms[0], requestWord)
}

func requestWord(form string) bool {
	switch form {
	case "know", "people", "anyone", "someone", "love", "like", "enjoy", "live", "work", "based", "who", "i'm", "i’m", "going", "there",
		"friends", "contacts", "person", "everyone", "everybody", "anybody", "somebody", "you", "show", "find", "list", "about", "into":
		return true
	}
	return lexical.IsStopWord(form)
}

func cleanQuestion(rest string) string {
	clean := strings.Map(func(r rune) rune {
		if r != '"' && unicode.IsPunct(r) {
			return -1
		}
		return r
	}, textmatch.Fold(rest))
	return strings.Join(strings.Fields(clean), " ")
}

// A profile can hold the same value in several fields.
func addPerson(people []int, i int) []int {
	if len(people) == 0 || people[len(people)-1] != i {
		people = append(people, i)
	}
	return people
}

type holders struct {
	people  []int
	starter string
}

type knownValues struct {
	profiles []store.AskProfile
	values   map[Facet]holders
	longest  int
}

func (index *knownValues) build() {
	index.values = map[Facet]holders{}
	for i, p := range index.profiles {
		for _, f := range p.Fields {
			for v := range facets(f) {
				index.longest = max(index.longest, len(strings.Fields(v.Value)))
				key := v.key()
				h := index.values[key]
				h.people = addPerson(h.people, i)
				// Every place match counts, but only a postal locality can name a starter.
				if h.starter == "" && (v.Kind != "place" || v.Value == f.City && strings.IndexFunc(f.City, unicode.IsDigit) == -1) {
					h.starter = v.Value
				}
				index.values[key] = h
			}
		}
	}
}

// Leave ambiguous values and phrases like "Lisbon office" as words.
// A shorter filter would hide people who match the whole phrase.
func (index *knownValues) lookup(words, kinds []string) (Facet, int) {
	if index.values == nil {
		index.build()
	}
	for n := min(len(words), index.longest); n > 0; n-- {
		run := strings.Join(words[:n], " ")
		for _, cutset := range []string{"?!,", "?!.,"} {
			value := strings.TrimRight(run, cutset)
			var match Facet
			for _, kind := range kinds {
				facet := Facet{kind, value}
				if _, ok := index.values[facet.key()]; ok {
					if match.Kind != "" {
						return Facet{}, 0
					}
					match = facet
				}
			}
			if match.Kind != "" {
				if n < len(words) && placeQualifier(words[n]) {
					return Facet{}, 0
				}
				return match, n
			}
		}
	}
	return Facet{}, 0
}

func placeQualifier(word string) bool {
	switch strings.TrimRight(strings.ToLower(word), "?!.,") {
	case "office", "team", "branch", "area", "studio", "campus", "street", "road":
		return true
	}
	return false
}

func (q *question) extractKnown(words []string, index *knownValues) string {
	var rest []string
	for i := 0; i < len(words); i++ {
		kinds := after[strings.ToLower(words[i])]
		start := i + 1
		if start < len(words) {
			if pair := after[strings.ToLower(words[i]+" "+words[start])]; pair != nil {
				kinds = pair
				start++
			}
		}
		if kinds != nil {
			if f, n := index.lookup(words[start:], kinds); n > 0 {
				q.filters = append(q.filters, f)
				q.plainFilter = true
				i = start + n - 1
				continue
			}
		}
		rest = append(rest, words[i])
	}
	return strings.Join(rest, " ")
}

func (f Facet) key() Facet {
	return Facet{f.Kind, store.DirectoryFilterText(f.Value)}
}

// A postcode word has at least three digits or mixes letters and digits.
// Keep short numbers in names such as "District 9".
var postcode = regexp.MustCompile(`\d.*\d.*\d|\d.*\pL|\pL.*\d`)

func trimPostcode(text string) span {
	run := text
	words := strings.Fields(run)
	for len(words) > 0 && postcode.MatchString(words[0]) {
		run = strings.TrimSpace(run[len(words[0]):])
		words = words[1:]
	}
	start := len(text) - len(run)
	for i := len(words) - 1; i >= 0 && postcode.MatchString(words[i]); i-- {
		run = strings.TrimSpace(run[:len(run)-len(words[i])])
	}
	return span{start, start + len(strings.TrimSuffix(run, ","))}
}

// Each run of whole comma-separated parts is a place. Keep its position
// so "ON" marks the province even when the city is "Toronto".
func facets(f store.AskField) iter.Seq2[Facet, span] {
	return func(yield func(Facet, span) bool) {
		switch f.Field {
		case "category", "organization":
			yield(Facet{f.Field, f.Text}, span{0, len(f.Text)})
		case "place":
			var starts []int
			offset := 0
			for raw := range strings.SplitSeq(f.Text, ",") {
				value := strings.TrimSpace(raw)
				start := offset + strings.Index(raw, value)
				offset += len(raw) + 1
				if value == "" {
					continue
				}
				starts = append(starts, start)
				end := start + len(value)
				for _, a := range starts {
					run := f.Text[a:end]
					if !yield(Facet{f.Field, run}, span{a, end}) {
						return
					}
					short := trimPostcode(run)
					if short.start < short.end && short.end-short.start < len(run) {
						if !yield(Facet{f.Field, run[short.start:short.end]}, span{a + short.start, a + short.end}) {
							return
						}
					}
				}
			}
		}
	}
}
