package mcp

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/peoplebrowser"
	"go.kenn.io/msgvault/internal/query/querytest"
	"go.kenn.io/msgvault/internal/store"
)

func recallFixture(groups ...peoplebrowser.AttributeGroup) *recordingPeopleBackend {
	return &recordingPeopleBackend{attributes: &peoplebrowser.Attributes{PersonID: 7, Groups: groups}}
}

func recallText(id, seconds int64, text string) store.PersonAttributeValue {
	return store.PersonAttributeValue{ID: id, CreatedAt: time.Unix(seconds, 0), Value: store.AttributeValue{Type: store.AttributeValueText, Text: &text}}
}

func callRecall(t *testing.T, b *recordingPeopleBackend, args map[string]any) personRecallResponse {
	t.Helper()
	args["person_id"] = 7
	raw := rawCallTool(t, peopleToolOptions(b), ToolRecallPersonFacts, args)
	text := task5AssertRawJSONParity(t, raw)
	if limit, ok := args["max_bytes"].(int); ok {
		require.LessOrEqual(t, len(text), limit)
	}
	var result personRecallResponse
	require.NoError(t, json.Unmarshal([]byte(text), &result))
	assert.Equal(t, int64(7), result.PersonID)
	return result
}

func TestMCPRecallPersonFactsRanking(t *testing.T) {
	b := recallFixture(
		peoplebrowser.AttributeGroup{Current: []store.PersonAttributeValue{
			recallText(5, 5, "news"),
			recallText(4, 5, "weather"),
			recallText(3, 3, "travel travel travel"),
			recallText(2, 1, "Travel café"),
			recallText(1, 0, "café"),
		}},
		peoplebrowser.AttributeGroup{
			Definition: store.AttributeDefinition{Label: "Journey", Slug: "trip_plans"},
			Current:    []store.PersonAttributeValue{recallText(6, 2, "Travel\rTokyo")},
		},
	)
	for _, tc := range []struct {
		q    string
		want []int64
	}{
		{"", []int64{5, 4, 3, 2, 1, 6}},
		{"!?", []int64{5, 4, 3, 2, 1, 6}},
		{"trav", []int64{4, 5, 3, 6, 2, 1}},
		// Café alone ties travel alone despite the repeated query and value words.
		{"travel travel CAFE\u0301", []int64{2, 4, 1, 5, 3, 6}},
		{"weather news tokyo", []int64{4, 5, 6, 3, 2, 1}},
		{"journey", []int64{6, 4, 5, 3, 2, 1}},
		{"plans", []int64{6, 4, 5, 3, 2, 1}},
	} {
		args := map[string]any{}
		if tc.q != "" {
			args["query"] = tc.q
		}
		result := callRecall(t, b, args)
		var ids []int64
		for _, r := range result.Rows {
			ids = append(ids, r.ValueID)
		}
		assert.Equal(t, tc.want, ids, tc.q)
		assert.Zero(t, result.Dropped)
		assert.False(t, result.Truncated)
	}
}

func TestMCPRecallPersonFactsBudget(t *testing.T) {
	values := []store.PersonAttributeValue{recallText(1, 1, "travel \"東京\"")}
	for id := int64(12); id <= 20; id++ {
		values = append(values, recallText(id, id, "unrelated longer update"))
	}
	b := recallFixture(
		peoplebrowser.AttributeGroup{Definition: store.AttributeDefinition{IsSensitive: true}, Current: []store.PersonAttributeValue{recallText(10, 12, "travel secret")}},
		peoplebrowser.AttributeGroup{Definition: store.AttributeDefinition{UniversalID: store.AttributeUniversalIDNotes}, Current: []store.PersonAttributeValue{recallText(11, 12, "travel secret")}},
		peoplebrowser.AttributeGroup{Current: values})
	full := callRecall(t, b, map[string]any{"query": "travel"})
	require.Len(t, full.Rows, 10)
	assert.Equal(t, int64(1), full.Rows[0].ValueID)
	assert.Equal(t, int64(20), full.Rows[1].ValueID)
	for _, n := range []int{0, 1, 2, 10} {
		want := personRecallResponse{PersonID: 7, Rows: full.Rows[:n], Dropped: 10 - n, Truncated: n != 10}
		encoded, err := json.Marshal(want)
		require.NoError(t, err)
		got := callRecall(t, b, map[string]any{"query": "travel", "max_bytes": len(encoded)})
		assert.Equal(t, want, got)
		if n == 0 {
			raw := rawCallTool(t, peopleToolOptions(b), ToolRecallPersonFacts, map[string]any{"person_id": 7, "max_bytes": len(encoded) - 1})
			assert.Contains(t, toolErrorTextFromResult(t, raw), "max_bytes")
			continue
		}
		short := callRecall(t, b, map[string]any{"query": "travel", "max_bytes": len(encoded) - 1})
		assert.Equal(t, full.Rows[:n-1], short.Rows)
		assert.Equal(t, 11-n, short.Dropped)
		assert.True(t, short.Truncated)
	}
	empty := callRecall(t, recallFixture(), map[string]any{"max_bytes": 100})
	assert.Empty(t, empty.Rows)
	assert.False(t, empty.Truncated)
	t.Run("exact wire size", func(t *testing.T) {
		const value = "A&B<>\u2028"
		b := recallFixture(peoplebrowser.AttributeGroup{Current: []store.PersonAttributeValue{recallText(1, 1, value)}})
		raw := rawCallTool(t, peopleToolOptions(b), ToolRecallPersonFacts, map[string]any{"person_id": 7})
		text := task5AssertRawJSONParity(t, raw)
		assert.Contains(t, text, `A\u0026B\u003c\u003e\u2028`)
		exact := callRecall(t, b, map[string]any{"max_bytes": len(text)})
		require.Len(t, exact.Rows, 1)
		assert.Equal(t, value, exact.Rows[0].Text.Value)
		short := callRecall(t, b, map[string]any{"max_bytes": len(text) - 1})
		assert.Empty(t, short.Rows)
		assert.Equal(t, 1, short.Dropped)
		assert.True(t, short.Truncated)
	})
	t.Run("skip oversized row and continue", func(t *testing.T) {
		b := recallFixture(peoplebrowser.AttributeGroup{Current: []store.PersonAttributeValue{
			recallText(1, 1, "Travel plans for Tokyo"),
			recallText(2, 2, "Travel postponed until March"),
			recallText(3, 3, strings.Repeat("Bio ", 256)),
		}})
		result := callRecall(t, b, map[string]any{"query": "travel plans", "max_bytes": 512})
		require.Len(t, result.Rows, 2)
		assert.Equal(t, "Travel plans for Tokyo", result.Rows[0].Text.Value)
		assert.Equal(t, "Travel postponed until March", result.Rows[1].Text.Value)
		assert.Equal(t, 1, result.Dropped)
		assert.True(t, result.Truncated)
	})
}

func TestMCPRecallPersonFactsJSONRanking(t *testing.T) {
	const raw = `{"detail":"flight\nTokyo","number":9007199254740993}`
	b := recallFixture(
		peoplebrowser.AttributeGroup{
			Definition: store.AttributeDefinition{Label: "Update", Slug: "update", ValueType: store.AttributeValueText},
			Current:    []store.PersonAttributeValue{recallText(1, 2, "Weather")},
		},
		peoplebrowser.AttributeGroup{
			Definition: store.AttributeDefinition{Label: "Booking", Slug: "booking", ValueType: store.AttributeValueJSON},
			Current: []store.PersonAttributeValue{{
				ID: 2, CreatedAt: time.Unix(1, 0),
				Value: store.AttributeValue{Type: store.AttributeValueJSON, JSON: []byte(raw)},
			}},
		},
	)
	want := personRecallResponse{PersonID: 7, Dropped: 1, Truncated: true, Rows: []personRecallRow{{
		ValueID: 2, Text: personRecallText{Label: "Booking", Slug: "booking", Type: "json", Value: raw},
	}}}
	encoded, err := json.Marshal(want)
	require.NoError(t, err)
	for _, query := range []string{"Tokyo", "9007199254740993"} {
		got := callRecall(t, b, map[string]any{"query": query, "max_bytes": len(encoded)})
		assert.Equal(t, want, got, query)
	}
}

func TestMCPRecallPersonFactsMultilineValue(t *testing.T) {
	for _, sep := range []string{"\n", "\r\n", "\r"} {
		b := recallFixture(peoplebrowser.AttributeGroup{Current: []store.PersonAttributeValue{
			recallText(2, 1, "Travel"+sep+"Tokyo"),
		}})
		result := callRecall(t, b, map[string]any{})
		require.Len(t, result.Rows, 1)
		assert.Equal(t, "Travel\nTokyo", result.Rows[0].Text.Value, "separator %q", sep)
	}
}

func TestMCPRecallPersonFactsValues(t *testing.T) {
	group := func(id int64, slug string, value store.AttributeValue) peoplebrowser.AttributeGroup {
		return peoplebrowser.AttributeGroup{
			Definition: store.AttributeDefinition{ID: id, Label: "\x1b[31mTrip", Slug: slug, ValueType: value.Type, RecordTarget: value.RecordType},
			Current:    []store.PersonAttributeValue{{ID: id, DefinitionID: id, DefinitionSlug: slug, Value: value}},
		}
	}
	b := recallFixture(
		group(1, "departure", store.AttributeValue{Type: store.AttributeValueDate, Date: new("2026-03-07")}),
		group(2, "details", store.AttributeValue{Type: store.AttributeValueJSON, JSON: []byte(`{"x":1}`)}),
		group(3, "companion", store.AttributeValue{Type: store.AttributeValueRecordReference, RecordType: new("person"), RecordID: new(int64(8))}),
		group(4, "agency", store.AttributeValue{Type: store.AttributeValueRecordReference, RecordType: new("organization"), RecordID: new(int64(9))}),
	)
	raw := rawCallTool(t, peopleToolOptions(b), ToolRecallPersonFacts, map[string]any{"person_id": 7})
	rows, ok := toolStructuredContent(t, raw)["rows"].([]any)
	require.True(t, ok, "expected an array of recall rows")
	require.Len(t, rows, 4)
	for i, want := range []struct{ slug, typ, value string }{
		{"departure", "date", "2026-03-07"},
		{"details", "json", `{"x":1}`},
		{"companion", "record_reference", "person:8"},
		{"agency", "record_reference", "organization:9"},
	} {
		assert.Equal(t, map[string]any{"value_id": float64(i + 1), "untrusted_text": map[string]any{
			"label": "Trip", "slug": want.slug, "type": want.typ, "value": want.value,
		}}, rows[i])
	}
	assert.Equal(t, int64(7), b.attributesPersonID)
}

func TestMCPRecallPersonFactsContract(t *testing.T) {
	withoutPeople := toolsByName(t, rawListTools(t, ServeOptions{Engine: &querytest.MockEngine{}}, true))
	assert.NotContains(t, withoutPeople, ToolRecallPersonFacts)
	b := recallFixture()
	opts := peopleToolOptions(b)
	listed := toolsByName(t, rawListTools(t, opts, false))
	tool := listed[ToolRecallPersonFacts]
	assert.Equal(t, []string{"max_bytes", "person_id", "query"}, toolPropertyNames(t, tool))
	assert.Equal(t, true, toolReadOnlyHint(t, tool))
	assert.Contains(t, tool, "outputSchema")
	for _, args := range []map[string]any{
		{},
		{"person_id": 0},
		{"person_id": 7, "query": 1},
		{"person_id": 7, "max_bytes": 0},
		{"person_id": 7, "max_bytes": 1.5},
		{"person_id": 7, "max_bytes": 1 << 53}} {
		b.attributesPersonID = -1
		assert.Equal(t, true, rawCallTool(t, opts, ToolRecallPersonFacts, args)["isError"], "%v", args)
		assert.Equal(t, int64(-1), b.attributesPersonID, "%v", args)
	}
	b.attributesErr = codedPeopleError{code: "person_profile_not_found"}
	missing := rawCallTool(t, opts, ToolRecallPersonFacts, map[string]any{"person_id": 404})
	assert.Contains(t, toolErrorTextFromResult(t, missing), personProfileNotFoundMessage)
}
