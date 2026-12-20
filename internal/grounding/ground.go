// Package grounding locates evidence in a single source excerpt.
package grounding

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type Kind int

const (
	Text  Kind = iota // Fold curly quotes and collapse whitespace.
	Exact             // Verbatim substring, including whitespace.
	Number
	Date
	ID
)

type Status int

const (
	Missing Status = iota
	Unique
	Ambiguous
)

// Match reports the first occurrence in half-open rune offsets in the original source.
type Match struct {
	Status     Status
	Start, End int
}

// Grounded counts overlapping occurrences. Dates and IDs require whole literal tokens.
func Grounded(source, value string, kind Kind) Match {
	var positions []int
	switch kind {
	case Number:
		return matchNumber(source, value)
	case Text:
		source, positions = normalize(source, true)
		value = NormalizeText(value)
	case Date, ID:
		if strings.TrimSpace(value) == "" {
			return Match{}
		}
	case Exact:
	default:
		return Match{}
	}
	if value == "" {
		return Match{}
	}
	var result Match
	for offset := 0; offset < len(source); {
		i := strings.Index(source[offset:], value)
		if i < 0 {
			break
		}
		start := offset + i
		end := start + len(value)
		offset = start + 1
		if (kind == Date || kind == ID) && !wholeToken(source, start, end, kind) {
			continue
		}
		if result.Status == Unique {
			result.Status = Ambiguous
			break
		}
		result = runeMatch(source, start, end)
		if kind == Text {
			result.Start, result.End = positions[result.Start], positions[result.End-1]+1
		}
	}
	return result
}

func runeMatch(source string, start, end int) Match {
	first := utf8.RuneCountInString(source[:start])
	return Match{Unique, first, first + utf8.RuneCountInString(source[start:end])}
}

// NormalizeText uses the same spelling as Text for retained quote comparisons.
func NormalizeText(text string) string {
	normalized, _ := normalize(text, false)
	return normalized
}

func normalize(text string, track bool) (string, []int) {
	var out strings.Builder
	var positions []int
	space := false
	index := 0
	for _, r := range text {
		if unicode.IsSpace(r) {
			space = out.Len() > 0
			index++
			continue
		}
		if space {
			out.WriteByte(' ')
			if track {
				positions = append(positions, index-1)
			}
			space = false
		}
		switch r {
		case '‘', '’':
			r = '\''
		case '“', '”':
			r = '"'
		}
		out.WriteRune(r)
		if track {
			positions = append(positions, index)
		}
		index++
	}
	return out.String(), positions
}

func word(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) || r == '_'
}

// Check both sides so a separator inside a date or ID isn't mistaken for punctuation.
func wholeToken(source string, start, end int, kind Kind) bool {
	left, n := utf8.DecodeLastRuneInString(source[:start])
	before, _ := utf8.DecodeLastRuneInString(source[:start-n])
	right, n := utf8.DecodeRuneInString(source[end:])
	after, _ := utf8.DecodeRuneInString(source[end+n:])
	if word(left) || word(right) {
		return false
	}
	if kind == Number {
		// A valid sign before a currency symbol is already part of the token.
		if unicode.Is(unicode.Sc, left) && strings.ContainsRune("+−-", before) {
			return false
		}
		if strings.ContainsRune("+−-.", left) || left == ',' && (unicode.IsDigit(before) || before == ',') {
			return false
		}
		if (right == ',' || right == '.') && (unicode.IsDigit(after) || after == ',') {
			return false
		}
	}
	return !joined(left, before) && !joined(right, after)
}

func joined(separator, neighbor rune) bool {
	if separator == ':' {
		return unicode.IsDigit(neighbor)
	}
	return strings.ContainsRune("-./+", separator) && word(neighbor)
}
