package textutil

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// Fold normalizes canonically equivalent spellings before Unicode case folding.
func Fold(value string) string {
	return cases.Fold().String(norm.NFC.String(value))
}

// FoldedWords returns runs of Unicode letters and numbers in folded text.
func FoldedWords(value string) []string {
	return strings.FieldsFunc(Fold(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
}
