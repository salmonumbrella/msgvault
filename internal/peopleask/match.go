package peopleask

import (
	"cmp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/kit/search/lexical"
	"go.kenn.io/kit/search/textmatch"
	"go.kenn.io/kit/textcut"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/textimport"
	"go.kenn.io/msgvault/internal/textutil"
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
	return mark(store.AskField{Field: field, Label: label, Text: text}, []span{{0, len(text)}})
}

type span struct{ start, end int }

func word(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }

func find(text, term string, allowPrefix bool) []span {
	var hits []span
	unspaced := lexical.ContainsUnspaced(term)
	prefix := allowPrefix && !unspaced && utf8.RuneCountInString(term) >= 4
	for offset := 0; offset < len(text); {
		a, b, _ := textmatch.Find(text[offset:], term, true)
		if a < 0 {
			break
		}
		a, b = a+offset, b+offset
		left, _ := utf8.DecodeLastRuneInString(text[:a])
		if end, ok := matchEnd(text, b, prefix); unspaced || !word(left) && ok {
			hits = append(hits, span{a, end})
		}
		offset = b
	}
	return hits
}

func matchEnd(text string, end int, prefix bool) (int, bool) {
	for i, r := range text[end:] {
		if !word(r) {
			return end + i, true
		}
		if !prefix {
			return end, false
		}
	}
	return len(text), true
}

// Keep byte ranges in the original text even when folding changes its length.
func mark(f store.AskField, hits []span) MatchedField {
	slices.SortFunc(hits, func(a, b span) int { return cmp.Compare(a.start, b.start) })
	m := MatchedField{Field: f.Field, Label: f.Label}
	end := 0
	limit := len(textcut.PrefixRunes(f.Text, 110))
	if limit < len(f.Text) {
		end = hits[0].start
		for range 20 {
			if end == 0 {
				break
			}
			end = textutil.CharStart(f.Text, end-1)
		}
	}
	if end > 0 {
		m.Segments = append(m.Segments, Segment{Text: "…"})
		limit = end + len(textcut.PrefixRunes(f.Text[end:], 110))
	}
	for _, h := range hits {
		if h.start >= limit {
			break
		}
		h.end = min(h.end, limit)
		if h.end <= end {
			continue
		}
		if h.start > end {
			m.Segments = append(m.Segments, Segment{f.Text[end:h.start], false})
		}
		m.Segments = append(m.Segments, Segment{f.Text[max(end, h.start):h.end], true})
		end = h.end
	}
	if end < limit {
		m.Segments = append(m.Segments, Segment{f.Text[end:limit], false})
	}
	if limit < len(f.Text) {
		m.Segments = append(m.Segments, Segment{Text: "…"})
	}
	return m
}

func (f Facet) match(p *store.AskProfile) (MatchedField, bool) {
	if f.Kind == "email" {
		for _, email := range p.Emails {
			if start := strings.Index(email, f.Value); start >= 0 && (email == f.Value || strings.IndexByte(f.Value, '@') < 1) {
				hit := span{start, start + len(f.Value)}
				return mark(store.AskField{Field: "email", Label: "Email", Text: email}, []span{hit}), true
			}
		}
	}
	if f.Kind == "phone" {
		for _, phone := range p.Phones {
			if strings.HasSuffix(phone, f.Value) {
				return whole("phone", "Phone", phone), true
			}
		}
	}
	for _, field := range p.Fields {
		if field.Field == "attribute" {
			switch f.Kind {
			case "email":
				if strings.Contains(f.Value, "@") && store.DirectoryAddress(field.Text) == f.Value {
					return whole(field.Field, field.Label, field.Text), true
				}
			case "phone":
				if phone, err := textimport.NormalizePhone(field.Text); err == nil && strings.HasSuffix(phone, f.Value) {
					return whole(field.Field, field.Label, field.Text), true
				}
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
