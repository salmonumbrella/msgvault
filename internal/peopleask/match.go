package peopleask

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/kit/search/lexical"
	"go.kenn.io/kit/search/textmatch"
	"go.kenn.io/msgvault/internal/store"
)

type Segment struct {
	Text  string `json:"text"`
	Match bool   `json:"match"`
}

type MatchedField struct {
	Field    string    `json:"field"`
	Label    string    `json:"label"`
	Segments []Segment `json:"segments"`
}

func whole(field, label, text string) MatchedField {
	return MatchedField{field, label, []Segment{{text, true}}}
}

type span struct{ start, end int }

func word(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func find(text, term string) []span {
	var hits []span
	for offset := 0; offset < len(text); {
		a, b, _ := textmatch.Find(text[offset:], term, true)
		if a < 0 {
			break
		}
		a += offset
		b += offset
		left, _ := utf8.DecodeLastRuneInString(text[:a])
		right, _ := utf8.DecodeRuneInString(text[b:])
		if lexical.ContainsUnspaced(term) || !word(left) && !word(right) {
			hits = append(hits, span{a, b})
		}
		offset = b
	}
	return hits
}

// Keep byte ranges in the original text even when folding changes its length.
func mark(f store.AskField, hits []span) MatchedField {
	slices.SortFunc(hits, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	m := MatchedField{Field: f.Field, Label: f.Label}
	end := 0
	for _, h := range hits {
		if h.end <= end {
			continue
		}
		if h.start > end {
			m.Segments = append(m.Segments, Segment{f.Text[end:h.start], false})
		}
		m.Segments = append(m.Segments, Segment{f.Text[max(end, h.start):h.end], true})
		end = h.end
	}
	if end < len(f.Text) {
		m.Segments = append(m.Segments, Segment{f.Text[end:], false})
	}
	return m
}

func (f Facet) match(p *store.AskProfile) (MatchedField, bool) {
	if f.Kind == "email" {
		for _, email := range p.Emails {
			if start := strings.Index(email, f.Value); start >= 0 {
				hit := span{start, start + len(f.Value)}
				return mark(store.AskField{Field: "email", Label: "Email", Text: email}, []span{hit}), true
			}
		}
	}
	if f.Kind == "phone" && slices.Contains(p.Phones, f.Value) {
		return whole("phone", "Phone", f.Value), true
	}
	for _, field := range p.Fields {
		if field.Field == "attribute" && (f.Kind == "email" || f.Kind == "phone") {
			if value, ok := contact(field.Text); ok && value == f {
				return whole(field.Field, field.Label, field.Text), true
			}
		}
		if field.Field != f.Kind {
			continue
		}
		for v, position := range facets(field) {
			if v.key() == f.key() {
				return mark(field, []span{position}), true
			}
		}
	}
	return MatchedField{}, false
}
