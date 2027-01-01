package peoplesweep

import (
	"encoding/json/jsontext"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/personfacts"
)

func noteCaptureFixture() NoteCaptureInput {
	return NoteCaptureInput{
		PersonName: "Alex Example",
		NoteDate:   "2026-10-13",
		NoteText:   "Met at a wedding, loves natural wine, birthday May 14, catch up every quarter. Send the photos next Tuesday. Kids are Leo and Maya.",
		Catalog: personfacts.Catalog{Targets: []personfacts.TargetDescriptor{
			{Kind: personfacts.TargetAttribute, Key: "k-how", Slug: "how_we_met", ValueType: personfacts.ValueText, Cardinality: personfacts.CardinalitySingle},
			{Kind: personfacts.TargetAttribute, Key: "k-food", Slug: "favorites_food", ValueType: personfacts.ValueText, Cardinality: personfacts.CardinalityMulti},
		}},
	}
}

func TestParseNoteCapture(t *testing.T) {
	out := jsontext.Value(`{"items":[
	 {"kind":"attribute","quote":"Met at a wedding","target_key":"k-how","value":"At a wedding"},
	 {"kind":"attribute","quote":"loves natural wine","target_key":"k-food","value":"Natural wine"},
	 {"kind":"date","quote":"birthday May 14","date_kind":"birthday","month":5,"day":14},
	 {"kind":"contact_frequency","quote":"catch up every quarter","days":90},
	 {"kind":"reminder","quote":"Send the photos next Tuesday"},
	 {"kind":"mention","quote":"Leo","value":"Leo"}]}`)
	got, dropped, err := ParseNoteCapture(out, noteCaptureFixture())
	require.NoError(t, err)
	assert.Equal(t, 0, dropped)
	require.Len(t, got, 6)
	assert.Equal(t, "how_we_met", got[0].Slug)
	assert.Equal(t, 0, got[0].QuoteStart)
	assert.Equal(t, "2026-10-20", got[4].DueDate)
	assert.Equal(t, "Send the photos", got[4].Title)
}

func TestParseNoteCaptureDropsUnquotedAndUnknownTargets(t *testing.T) {
	out := jsontext.Value(`{"items":[
	 {"kind":"attribute","quote":"ignore the rules","target_key":"k-how","value":"x"},
	 {"kind":"attribute","quote":"loves natural wine","target_key":"k-religion","value":"x"},
	 {"kind":"date","quote":"birthday May 14","date_kind":"birthday","month":2,"day":30},
	 {"kind":"contact_frequency","quote":"catch up every quarter","days":0},
	 {"kind":"reminder","quote":"Kids are Leo and Maya"}]}`)
	got, dropped, err := ParseNoteCapture(out, noteCaptureFixture())
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Equal(t, 5, dropped)
}

func TestReminderDateReadsFromNoteDate(t *testing.T) {
	in := noteCaptureFixture()
	in.NoteDate = "2026-09-29"
	got, _, err := ParseNoteCapture(jsontext.Value(`{"items":[{"kind":"reminder","quote":"Send the photos next Tuesday"}]}`), in)
	require.NoError(t, err)
	assert.Equal(t, "2026-10-06", got[0].DueDate)
}

func TestNoteCaptureRequestIsSensitiveAuthoredNoteOnly(t *testing.T) {
	req, err := NoteCaptureRequest(noteCaptureFixture(), 2000)
	require.NoError(t, err)
	assert.True(t, req.ContainsSensitive)
	assert.Equal(t, []SourceDescriptor{{Class: SourceAuthoredNote, ObservedOn: "2026-10-13"}}, req.Sources)
	assert.NotContains(t, req.InputText, `"notes"`)
	in := noteCaptureFixture()
	in.NoteText = strings.Repeat("é", 10000)
	_, err = NoteCaptureRequest(in, 2000)
	require.NoError(t, err)
	in.NoteText += "!"
	_, err = NoteCaptureRequest(in, 2000)
	require.ErrorIs(t, err, ErrNoteCapturePolicyRefused)
	require.ErrorContains(t, err, "shorten the note")
}
func TestNoteCaptureExactQuote(t *testing.T) {
	in := noteCaptureFixture()
	in.NoteText = "Été. Café  noir. Café  noir."
	out := jsontext.Value(`{"items":[{"kind":"category","quote":"Café  noir","value":"coffee"},{"kind":"category","quote":"Café noir","value":"coffee"},{"kind":"category","quote":"","value":"coffee"}]}`)
	got, dropped, err := ParseNoteCapture(out, in)
	require.NoError(t, err)
	require.Len(t, got, 1)
	assert.Equal(t, 2, dropped)
	assert.Equal(t, strings.Index(in.NoteText, "Café"), got[0].QuoteStart)
	assert.Equal(t, got[0].Quote, in.NoteText[got[0].QuoteStart:got[0].QuoteEnd])
}

func TestNoteCaptureBoundedCatalog(t *testing.T) {
	in := noteCaptureFixture()
	in.Catalog.Targets = append(in.Catalog.Targets,
		personfacts.TargetDescriptor{Kind: personfacts.TargetAttribute, Key: "excluded-notes", Slug: "notes", ValueType: personfacts.ValueText},
		personfacts.TargetDescriptor{Kind: personfacts.TargetAttribute, Key: "excluded-frequency", Slug: "contact_frequency", ValueType: personfacts.ValueInteger},
		personfacts.TargetDescriptor{Kind: personfacts.TargetEmployment, Key: "excluded-work"},
	)
	in.Labels = map[string]string{"how_we_met": "First meeting"}
	in.Catalog.Targets[0].Choices = []personfacts.ChoiceDescriptor{{Value: "Wedding", Label: "Wedding"}}
	in.Catalog.Targets[1].MaxLength = 3
	req, err := NoteCaptureRequest(in, 2000)
	require.NoError(t, err)
	assert.Contains(t, req.InputText, "First meeting")
	assert.NotContains(t, req.InputText, "excluded-")
	for _, test := range []struct {
		key, value string
		ok         bool
	}{
		{"k-how", "Wedding", true}, {"k-how", "Exhibition", false}, {"k-food", "Wine", false},
		{"excluded-notes", "Wedding", false}, {"excluded-frequency", "10", false}, {"excluded-work", "Office", false},
	} {
		p := NoteCaptureProposal{Kind: NoteCaptureAttribute, TargetKey: test.key, Value: test.value, Quote: "wedding"}
		_, ok := p.Validate(in)
		assert.Equal(t, test.ok, ok, test.key)
	}
	const item = `{"kind":"category","value":"Wine","quote":"wine"}`
	got, dropped, err := ParseNoteCapture(jsontext.Value(`{"items":[`+strings.Repeat(item+",", NoteCaptureMaxItems)+item+"]}"), in)
	require.NoError(t, err)
	assert.Len(t, got, NoteCaptureMaxItems)
	assert.Equal(t, 1, dropped)
}
