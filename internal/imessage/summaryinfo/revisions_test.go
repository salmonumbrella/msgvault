package summaryinfo

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/imessageblob"
)

func TestParseRevisions(t *testing.T) {
	parts := imessageblob.OriginalParts{"0": {"lo": 0, "le": 2}, "1": {"lo": 2, "le": 3}}
	latest := map[string][]any{"1": {
		map[string]any{"t": imessageblob.Streamtyped("first")},
		map[string]any{"t": map[string]any{}},
		42,
		map[string]any{"t": imessageblob.AttributedBody("last")},
	}}
	withdrawn := imessageblob.OriginalParts{"0": parts["0"], "1": {"lo": -1, "le": 99}}
	broken := imessageblob.EditHistory{"1": {{"t": []byte("invalid")}}}
	for _, tc := range []struct {
		name                   string
		blob                   []byte
		want                   string
		edits, retracted, full bool
	}{
		{"latest edit", imessageblob.RevisionBlob(t, parts, latest), "😀last", true, false, false},
		{"longer first part", imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("Hello")}}}), "Helloabc", true, false, false},
		{"same length", imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("Hi")}}}), "Hiabc", true, false, false},
		{"partial retraction", imessageblob.RevisionBlob(t, parts, nil, -1, 0, 0, 2), "abc", false, true, false},
		{"retracted edit with negative location", imessageblob.RevisionBlob(t, withdrawn, broken, 1), "😀", true, true, false},
		{"retracted malformed history", imessageblob.RevisionBlob(t, parts, map[string]any{"0": "invalid"}, 0), "abc", true, true, false},
		{"full retraction", imessageblob.RevisionBlob(t, parts, nil, 1, 0), "", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ParseRevisions(tc.blob)
			assert.Equal(t, tc.edits, r.hasEdits)
			assert.Equal(t, tc.retracted, len(r.retracted) > 0)
			assert.Equal(t, tc.full, r.FullyRetracted())
			if tc.full {
				return
			}
			got, ok := r.Current("😀abc")
			assert.True(t, ok)
			assert.Equal(t, tc.want, got)
		})
	}

	for name, blob := range map[string][]byte{
		"malformed":     []byte("broken"),
		"empty":         nil,
		"missing parts": imessageblob.RevisionBlob(t, nil, latest),
		"no revisions":  imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"1": {}}, 4),
	} {
		t.Run(name, func(t *testing.T) {
			r := ParseRevisions(blob)
			assert.False(t, r.Changed())
			assert.False(t, r.FullyRetracted())
		})
	}
}

func TestCurrentTextRejectsInvalidParts(t *testing.T) {
	parts := imessageblob.OriginalParts{"0": {"lo": 0, "le": 1}, "1": {"lo": 1, "le": 1}}
	overlap := imessageblob.OriginalParts{"0": {"lo": 0, "le": 2}, "1": parts["1"]}
	edit := imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("x")}}}
	for name, blob := range map[string][]byte{
		"missing part":             imessageblob.RevisionBlob(t, imessageblob.OriginalParts{"0": parts["0"], "2": parts["1"]}, nil, 0),
		"invalid edit":             imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"0": {{"t": []byte("broken")}}}),
		"malformed history":        imessageblob.RevisionBlob(t, parts, map[string]any{"0": "invalid"}),
		"scalar latest edit":       imessageblob.RevisionBlob(t, parts, map[string][]any{"0": {42}}),
		"malformed latest edit":    imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"0": {{"t": map[string]any{}}}}),
		"empty edit history":       imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"0": {}, "1": edit["0"]}),
		"overlapping retraction":   imessageblob.RevisionBlob(t, overlap, nil, 1),
		"overlap after retraction": imessageblob.RevisionBlob(t, overlap, nil, 0),
		"missing edited location":  imessageblob.RevisionBlob(t, imessageblob.OriginalParts{"0": {"le": 1}}, edit),
	} {
		t.Run(name, func(t *testing.T) {
			r := ParseRevisions(blob)
			require.True(t, r.Changed())
			body, ok := r.Current("ab")
			assert.False(t, ok)
			assert.Empty(t, body)
		})
	}
	for name, first := range map[string]map[string]int{
		"negative location":           {"lo": -1, "le": 1},
		"negative length":             {"lo": 0, "le": -1},
		"overflow":                    {"lo": 1, "le": math.MaxInt},
		"split surrogate":             {"lo": 0, "le": 1},
		"start inside surrogate pair": {"lo": 1, "le": 1},
		"missing length":              {"lo": 0},
	} {
		t.Run(name, func(t *testing.T) {
			parts := imessageblob.OriginalParts{"0": first, "1": {"lo": 2, "le": 3}}
			r := ParseRevisions(imessageblob.RevisionBlob(t, parts, nil, 1))
			body, ok := r.Current("😀abc")
			assert.False(t, ok)
			assert.Empty(t, body)
		})
	}
}
