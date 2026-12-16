package summaryinfo

import (
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/testutil/imessageblob"
	"howett.net/plist"
)

func TestDecodeHistory(t *testing.T) {
	parts := imessageblob.OriginalParts{"0": {"lo": 0, "le": 3}}
	events := imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("later alphabetically")}, {"t": imessageblob.AttributedBody("")}, {"t": imessageblob.Streamtyped("again")}}}
	valid := imessageblob.RevisionBlob(t, parts, events)
	malformedRange, err := plist.Marshal(map[string]any{
		"otr": map[string]any{"0": map[string]any{"lo": "bad"}, "1": map[string]any{"lo": 1}},
		"ec":  imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("visible")}}, "1": {{"t": imessageblob.Streamtyped("hidden")}}},
		"rp":  []int{1},
	}, plist.BinaryFormat)
	require.NoError(t, err)
	malformedRetraction, err := plist.Marshal(map[string]any{
		"otr": map[string]any{"0": map[string]any{"lo": 0}},
		"ec":  imessageblob.EditHistory{"0": {{"t": imessageblob.Streamtyped("hidden")}}},
		"rp":  []any{"0"},
	}, plist.BinaryFormat)
	require.NoError(t, err)
	for _, tc := range []struct {
		name          string
		summary, note any
		want          []PartHistory
		wantNote      string
	}{
		{"sparse damaged and retracted", imessageblob.RevisionBlob(t,
			imessageblob.OriginalParts{"0": {"lo": 0, "le": 1}, "2": {"lo": 1, "le": 1}, "4": {"lo": 2, "le": 1}},
			imessageblob.EditHistory{"0": {{"t": []byte("broken")}}, "2": {{"t": imessageblob.Streamtyped("survives")}}, "4": {{"t": imessageblob.Streamtyped("secret")}}}, 4), "independent", []PartHistory{{Part: 0, Note: "Edit history could not be read."}, {Part: 2, Versions: []string{"survives"}}}, "independent"},
		{"event order and empty text", valid, nil, []PartHistory{{Part: 0, Versions: []string{"later alphabetically", "", "again"}}}, ""},
		{"fully retracted", imessageblob.RevisionBlob(t, parts, events, 0), nil, nil, ""},
		{"bad event list", imessageblob.RevisionBlob(t, parts, map[string]any{"0": 42}), "independent", []PartHistory{{Part: 0, Note: "Edit history could not be read."}}, "independent"},
		{"empty event list", imessageblob.RevisionBlob(t, parts, imessageblob.EditHistory{"0": {}}), nil, nil, ""},
		{"malformed range", malformedRange, "independent", []PartHistory{{Part: 0, Versions: []string{"visible"}}}, "independent"},
		{"malformed retraction", malformedRetraction, "independent", nil, "independent"},
		{"bad plist", []byte("invalid"), "unreadable", nil, "unreadable"},
		// Defend against malformed external raw JSON even though the importer writes base64.
		{"bad base64", "%", "unreadable", nil, "unreadable"},
		{"note alone", nil, "unreadable", nil, "unreadable"},
		{"no optional fields", nil, nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fields := map[string]any{"body": "do not infer a version"}
			if tc.summary != nil {
				fields["message_summary_info"] = tc.summary
			}
			if tc.note != nil {
				fields["body_note"] = tc.note
			}
			raw, err := json.Marshal(fields)
			require.NoError(t, err)
			got, note := Decode(raw)
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.wantNote, note)
		})
	}
}
