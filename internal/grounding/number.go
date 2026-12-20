package grounding

import (
	"math/big"
	"regexp"
	"strings"
)

var numberToken = regexp.MustCompile(`-?[0-9]+(?:[,.][0-9]+)*(?:[eE][+-]?[0-9]+)?(?:[kKmMbB])?`)
var groupedDecimal = regexp.MustCompile(`^[+-]?[0-9]{1,3}(,[0-9]{3})+(\.[0-9]+)?$`)
var decimal = regexp.MustCompile(`^[+-]?[0-9]+(\.[0-9]+)?$`)

// NumberTokens returns byte ranges, keeping malformed groups and exponents
// together so they cannot supply a smaller number.
func NumberTokens(source string) [][]int {
	return numberToken.FindAllStringIndex(source, -1)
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
	if len(token) > 0 {
		switch token[len(token)-1] {
		case 'k', 'K':
			scale = 1000
		case 'm', 'M':
			scale = 1000000
		}
	}
	if scale != 1 {
		token = token[:len(token)-1]
	}
	token = Ungroup(token)
	if !decimal.MatchString(token) {
		return nil
	}
	value, ok := new(big.Rat).SetString(token)
	if !ok {
		return nil
	}
	return value.Mul(value, big.NewRat(scale, 1))
}

func matchNumber(source, value string) Match {
	want := amount(value)
	if want == nil {
		return Match{}
	}
	var result Match
	for _, span := range NumberTokens(source) {
		start, end := span[0], span[1]
		if start > 0 && source[start-1] == '+' {
			start--
		}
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
		result = runeMatch(source, start, end)
	}
	return result
}
