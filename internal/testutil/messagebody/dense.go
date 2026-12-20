package messagebody

import "strings"

// DenseShortTokenBody builds about 700 KB of distinct four-character tokens:
// three ASCII letters and one two-byte Cyrillic letter. A distinct lexeme
// costs more tsvector bytes than it takes as text, so this body overflows
// PostgreSQL's limit even inside the byte and character caps.
func DenseShortTokenBody() string {
	cyrillic := []rune("абвгдежзийклмнопрстуфхцчшщъыьэюя")
	var b strings.Builder
	for i := 0; b.Len() < 700_000; i++ {
		n := i
		for range 3 {
			b.WriteByte(byte('a' + n%26))
			n /= 26
		}
		b.WriteRune(cyrillic[n%len(cyrillic)])
		b.WriteByte(' ')
	}
	return b.String()
}
