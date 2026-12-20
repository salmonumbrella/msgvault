package grounding

import (
	"math/big"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Keep mail's original sign and separator rules. Only evidence matching
// includes a sign before a currency symbol and nonbreaking digit groups.
func numberPattern(prefix, separator string) *regexp.Regexp {
	return regexp.MustCompile(prefix + `[0-9]+(?:` + separator + `[0-9]+)*(?:[eE][+-]?[0-9]+)?[kKmMbB]?`)
}

// Allow horizontal spacing only around a currency marker. A standalone
// dash separated from a number can be a list marker or a range separator.
const (
	currencyGap = `[\t\p{Zs}]*`
	sign        = `[+−-]`
	currency    = `[A-Za-z]{0,3}\p{Sc}` + currencyGap
)

func signedPrefix(marker string) string {
	return `(?:` + sign + currencyGap + marker + `|` + marker + sign + currencyGap + `|` + sign + `)`
}

var numberToken = numberPattern(`-?`, "[,.]")

// Scan the entire signed marker so an unsupported prefix cannot expose
// unsigned digits. Only accept short regional markers such as US$ or Mex$.
// Punctuation followed by a space separates list items or sentences.
var amountToken = numberPattern(signedPrefix(`\p{L}*\p{Sc}`+currencyGap)+`?`, "(?:[\u00a0\u202f]+|[\u00a0\u202f]*[,.]+)")
var amountPrefix = regexp.MustCompile(`^(?:` + signedPrefix(currency) + `|` + currency + `)`)
var groupedDecimal = regexp.MustCompile(`^-?[0-9]{1,3}(,[0-9]{3})+(\.[0-9]+)?$`)
var decimal = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)

// NumberTokens returns mail record spellings, keeping malformed groups and exponents
// together so they cannot supply a smaller number.
func NumberTokens(source string) []string {
	return numberToken.FindAllString(source, -1)
}

// Ungroup removes commas only from correctly grouped decimal spellings.
func Ungroup(token string) string {
	if groupedDecimal.MatchString(token) {
		return strings.ReplaceAll(token, ",", "")
	}
	return token
}

func amount(token string) *big.Rat {
	scale := int64(1)
	if prefix := amountPrefix.FindString(token); prefix != "" {
		if strings.ContainsAny(prefix, "-−") {
			scale = -1
		}
		token = token[len(prefix):]
	}
	if len(token) == 0 || token[0] < '0' || token[0] > '9' {
		return nil
	}
	switch token[len(token)-1] {
	case 'k', 'K':
		scale *= 1000
		token = token[:len(token)-1]
	case 'm', 'M':
		scale *= 1000000
		token = token[:len(token)-1]
	}
	// Convert only consistent groups, then apply the same validation as mail.
	for _, sep := range []string{"\u00a0", "\u202f"} {
		if strings.Contains(token, sep) {
			if strings.Contains(token, ",") {
				return nil
			}
			token = strings.ReplaceAll(token, sep, ",")
		}
	}
	token = Ungroup(token)
	if !decimal.MatchString(token) {
		return nil
	}
	value, ok := new(big.Rat).SetString(token)
	if !ok {
		return nil
	}
	if scale == 1 {
		return value
	}
	return value.Mul(value, big.NewRat(scale, 1))
}

func matchNumber(source, value string) Match {
	want := amount(value)
	if want == nil {
		return Match{}
	}
	var result Match
	for offset := 0; offset < len(source); {
		span := amountToken.FindStringIndex(source[offset:])
		if span == nil {
			break
		}
		start, end := offset+span[0], offset+span[1]
		offset = end
		if !wholeToken(source, start, end, Number) {
			continue
		}
		got := amount(source[start:end])
		if got == nil || got.Cmp(want) != 0 {
			continue
		}
		if result.Status == Unique {
			result.Status = Ambiguous
			break
		}
		// A spaced sign needs the currency marker to retain its meaning
		// when the span is read on its own.
		if i := strings.IndexAny(source[start:end], "+−-"); i > 0 {
			_, size := utf8.DecodeRuneInString(source[start+i : end])
			if next := source[start+i+size]; next >= '0' && next <= '9' {
				start += i
			}
		}
		result = runeMatch(source, start, end)
	}
	return result
}
