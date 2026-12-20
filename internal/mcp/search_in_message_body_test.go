package mcp

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/query/querytest"
)

func TestSearchInMessageBodyAlternatives(t *testing.T) {
	for _, tc := range []struct {
		name, text, html, format, want string
		offset, line                   int
	}{
		{"HTML without stored plain text", "", "<p>Résumé</p>\n<p>delivery package</p>", bodyFormatHTML, "delivery", 19, 2},
		{"plain text preferred", "plain delivery", "<p>HTML delivery</p>", bodyFormatText, "delivery", 6, 1},
		{"shorter lowercase prefix", "İstanbul\nBudget", "", bodyFormatText, "Budget", 10, 2},
		{"shorter lowercase HTML prefix", "", "<p>İstanbul</p>\nBudget", bodyFormatHTML, "Budget", 17, 2},
		{"equal lowercase body length", "İ\nBudgetȺ", "", bodyFormatText, "Budget", 3, 2},
		{"long prefix", strings.Repeat("İ", 200) + "\nBudget", "", bodyFormatText, "Budget", 401, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert := assert.New(t)
			require := require.New(t)
			h := newTestHandlers(&querytest.MockEngine{
				Messages: map[int64]*query.MessageDetail{
					42: {ID: 42, BodyText: tc.text, BodyHTML: tc.html},
				},
			})
			matches := runTool[paginatedInMessageMatches](t, ToolSearchInMessage, h.searchInMessage, map[string]any{
				"id": float64(42), "query": strings.ToLower(tc.want),
			})
			require.Len(matches.Data, 1)
			match := matches.Data[0]
			require.NotNil(match.CharOffset)
			require.NotNil(match.Line)
			assert.Equal(tc.offset, *match.CharOffset)
			assert.Equal(tc.line, *match.Line)
			assert.True(utf8.ValidString(match.Snippet))
			assert.LessOrEqual(len(match.Snippet), searchContextChars)
			assert.Contains(match.Snippet, tc.want)
			// Use the returned byte offset in the real automatic body window.
			// HTML must stay raw here so offsets include markup and UTF-8 bytes.
			window := runTool[getMessageResponse](t, ToolGetMessage, h.getMessage, map[string]any{
				"id": float64(42), "offset": float64(*match.CharOffset), "max_chars": float64(len(tc.want)),
			})
			assert.Equal(tc.format, window.BodyFormat)
			assert.Equal(tc.want, window.BodyText+window.BodyHTML)
		})
	}
}

func TestFindTermMatchesOverlappingOriginalSpans(t *testing.T) {
	padding := strings.Repeat(".", 200)
	body := padding + "İİİ" + padding
	matches := findTermMatches(body, "ii")
	require.Len(t, matches, 2)
	// Each pair occupies four original bytes, leaving 148 bytes on each side.
	for i, pos := range []int{200, 202} {
		require.NotNil(t, matches[i].CharOffset)
		assert.Equal(t, pos, *matches[i].CharOffset)
		assert.Equal(t, body[pos-148:pos+4+148], matches[i].Snippet)
	}
}
