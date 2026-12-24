package sqldialect

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRebindPostgreSQL(t *testing.T) {
	tests := []struct {
		name, in, want string
	}{
		{"none", "SELECT 1", "SELECT 1"},
		{"one", "SELECT * FROM t WHERE a = ?", "SELECT * FROM t WHERE a = $1"},
		{"two", "INSERT INTO t (a, b) VALUES (?, ?)", "INSERT INTO t (a, b) VALUES ($1, $2)"},
		{"quoted_question_mark", "SELECT '? literal' FROM t WHERE x = ?",
			"SELECT '? literal' FROM t WHERE x = $1"},
		{"three_alternating",
			"SELECT * FROM t WHERE a = ? AND b = '?' AND c = ?",
			"SELECT * FROM t WHERE a = $1 AND b = '?' AND c = $2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, RebindPostgreSQL(tc.in), "RebindPostgreSQL(%q)", tc.in)
		})
	}
}

func TestEscapeTSQueryTerm(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"plain", "invoice", []string{"invoice"}},
		{"mixed", "新しいiPhone", []string{"新", "し", "い", "iPhone"}},
		{"digits", "๕่G໕G៥G", []string{"๕", "G", "໕", "G", "៥", "G"}},
		{"marks", "่ที่ກິកា", []string{"ที่", "ກິ", "កា"}},
		{"prolonged_sound", "スーパーSALE", []string{"ス", "ー", "パ", "ー", "SALE"}},
		{"unicode_kept", "café", []string{"café"}},
		{"strip_meta_inline", "in&voice|!", []string{"in", "voice"}},
		{"whitespace_splits", "hello world", []string{"hello", "world"}},
		{"all_meta_empty", "&|!():*\\'<>#$=", nil},
		{"colon_splits", "user:foo", []string{"user", "foo"}},

		// R3 regression cases: previously these leaked punctuation
		// into the tsquery argument and caused to_tsquery to error.
		{"dashes_only", "---", nil},
		{"hyphenated_word", "foo-bar", []string{"foo", "bar"}},
		{"email_address", "user@example.com",
			[]string{"user", "example", "com"}},
		{"dotted_acronym", "a.b.c", []string{"a", "b", "c"}},
		{"mixed_punct", "v1.2.3-rc.1",
			[]string{"v1", "2", "3", "rc", "1"}},
		{"trailing_punct", "invoice---", []string{"invoice"}},
		{"leading_punct", "---invoice", []string{"invoice"}},
		{"digit_only", "12345", []string{"12345"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, EscapeTSQueryTerm(tc.in), "EscapeTSQueryTerm(%q)", tc.in)
		})
	}
}

func TestSQLiteFTSExpr(t *testing.T) {
	tests := []struct {
		name      string
		terms     []string
		separator string
		want      string
	}{
		{"and_terms", []string{"security", "alert"}, " ", `"security"* "alert"*`},
		{"or_terms", []string{"sam", "weekly digest"}, " OR ", `"sam"* OR "weekly digest"*`},
		{"drops_tokenless_and_non_indexed_symbols", []string{"hello", "-", "!!!", "---", "©", "world"}, " ", `"hello"* "world"*`},
		{"all_tokenless_returns_empty", []string{"-", "---", "!!!", "©", "   \t\u00a0"}, " OR ", ""},
		{"escapes_quotes_and_strips_stars", []string{`a"b*c`}, " ", `"a""bc"*`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, SQLiteFTSExpr(tc.terms, tc.separator))
		})
	}
}

func TestSQLiteFTSExcludeExpr(t *testing.T) {
	tests := []struct {
		name  string
		terms []string
		want  string
	}{
		{"or_terms", []string{"sam", "weekly digest"}, `"sam"* OR "weekly digest"*`},
		{"drops_ascii_punctuation_and_whitespace", []string{"-", "---", "!!!", "   \t\u00a0"}, ""},
		{"preserves_unicode61_post61_emoji", []string{"🫨"}, `"🫨"*`},
		{"preserves_unicode61_emoji_with_ascii_punct", []string{"!!!", "🫨", "sam"}, `"🫨"* OR "sam"*`},
		{"escapes_quotes_and_strips_stars", []string{`a"b*c`}, `"a""bc"*`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, SQLiteFTSExcludeExpr(tc.terms))
		})
	}
}

func TestPostgreSQLSearchExcludeClauses(t *testing.T) {
	var args []any
	clauses := PostgreSQLSearchExcludeClauses([]string{"sam", "weekly digest", "---"}, false, func(v any) string {
		args = append(args, v)
		return "?"
	})
	assert.Len(t, clauses, 2)
	assert.Equal(t, []any{"sam:*", "weekly & digest:*"}, args)
	assert.Contains(t, clauses[0], "NOT COALESCE(")
	assert.Contains(t, clauses[1], "''weekly'' <-> ''digest'':*")

	// Body-only exclusions scope to weight D / search_fts_fields[5].
	var bodyArgs []any
	bodyClauses := PostgreSQLSearchExcludeClauses([]string{"sam", "อง๕ให"}, true, func(v any) string {
		bodyArgs = append(bodyArgs, v)
		return "?"
	})
	assert.Len(t, bodyClauses, 2)
	assert.Equal(t, []any{"sam:*", "อ & ง & ๕ & ใ & ห:*"}, bodyArgs)
	assert.Contains(t, bodyClauses[0], "sam:*D")
	assert.Contains(t, bodyClauses[1], "''อ ง ๕ ใ'':D <-> ''ห'':*D")
}

func TestSegmentFTSText(t *testing.T) {
	assert.Equal(t, "café 123", SegmentFTSText("café 123"))
	text, offsets := SegmentFTSTextOffsets("a東京b")
	assert.Equal(t, "a\ufffe東\ufffe京\ufffeb", text)
	assert.Equal(t, []int{0, 1, 1, 1, 1, 2, 3, 4, 4, 4, 4, 5, 6, 7, 7, 7, 7, 8}, offsets)
	text, offsets = SegmentFTSTextOffsets("ที่")
	assert.Equal(t, "ท\U00100e35\U00100e48", text)
	assert.Equal(t, []int{0, 1, 2, 3, 3, 3, 3, 6, 6, 6, 6, 9}, offsets)
	assert.Equal(t, text, SegmentFTSText("่ที่"))
	for _, input := range []string{"ที่", "ກິ", "កា", "東京", "abcที่東京123", "อง๕ให"} {
		once := SegmentFTSText(input)
		assert.Equal(t, once, SegmentFTSText(once), input)
	}
	text, offsets = SegmentFTSTextOffsets("東\ufffe京a")
	assert.Equal(t, "東\ufffe京\ufffea", text)
	assert.Equal(t, []int{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 9, 9, 9, 10}, offsets)
	marked, _ := FoldFTSText("ที่ກິកា")
	assert.Equal(t, "ที่ ກິ កា", marked)
	folded, mapping := FoldFTSText("A東京B")
	assert.Equal(t, "a 東 京 b", folded)
	assert.Equal(t, []int{0, 1, 1, 1, 1, 4, 4, 4, 4, 7, 7, 8}, mapping)
}
