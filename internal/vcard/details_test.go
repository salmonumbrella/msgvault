package vcard

import (
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"testing"
)

func TestReadCardDetails(t *testing.T) {
	for _, tc := range []struct {
		version Version
		lines   string
		want    []CardDetail
		unread  []UnreadDetail
	}{
		{Version21, `NOTE:C:\notes`, []CardDetail{{Kind: DetailNote, Value: `C:\notes`}}, nil},
		{Version30, "TEL;TYPE=CELL,PREF:123", []CardDetail{{Kind: DetailPhone, Value: "123", Types: []string{"cell"}, Pref: new(1)}}, nil},
		{Version40, `TEL;TYPE="voice,work";PREF=2:123`, []CardDetail{{Kind: DetailPhone, Value: "123", Types: []string{"voice", "work"}, Pref: new(2)}}, nil},
		{Version30, "item1.TEL:123\nitem2.EMAIL:a@example.com\nitem1.X-ABLabel:_$!<Mobile>!$_\nitem2.X-ABLabel:Boat\nitem3.X-ABLabel:House", []CardDetail{{Kind: DetailPhone, Value: "123", Label: "Mobile"}, {Kind: DetailEmail, Value: "a@example.com", Label: "Boat"}}, []UnreadDetail{{"X-ABLABEL", UnreadUnsupported}}},
		{Version30, "TEL:123\nTEL;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:=FF\nTEL;PREF=400:456", []CardDetail{{Kind: DetailPhone, Value: "123"}, {Kind: DetailPhone, Value: "456"}}, []UnreadDetail{{"TEL", UnreadValue}, {"TEL", UnreadMetadata}}},
		{Version40, "TITLE:Engineer\nORG:Example Labs;Research\nNOTE:Hello\nNOTE:Other\nTITLE:Director\nORG:Other Co\nADR:;;First Street;Example;;;\nADR:;;Second Street;Example;;;", []CardDetail{
			{Kind: DetailJob, Job: &Job{"Example Labs", "Engineer"}},
			{Kind: DetailNote, Value: "Hello"},
			{Kind: DetailNote, Value: "Other"},
			{Kind: DetailJob, Job: &Job{"Other Co", "Director"}},
			{Kind: DetailAddress, Value: "First Street, Example", Address: &PostalAddress{2: "First Street", 3: "Example"}},
			{Kind: DetailAddress, Value: "Second Street, Example", Address: &PostalAddress{2: "Second Street", 3: "Example"}},
		}, []UnreadDetail{{"ORG", UnreadUnsupported}}},
		{Version30, "NOTE:\nORG:\nADR:;;;;;;", nil, nil},
		{Version30, "NICKNAME:Ace\nURL:https://example.com/ada\nIMPP:xmpp:chat@example.com\nCATEGORIES:Friends\\, close,Team\nitem1.X-ABDATE:2001-02-03\nitem1.X-ABLabel:Graduation\nUID:example-1\nBDAY:20000101", nil, []UnreadDetail{
			{"NICKNAME", UnreadUnsupported}, {"URL", UnreadUnsupported}, {"IMPP", UnreadUnsupported},
			{"CATEGORIES", UnreadUnsupported}, {"CATEGORIES", UnreadUnsupported},
			{"X-ABDATE", UnreadUnsupported}, {"UID", UnreadUnsupported}, {"BDAY", UnreadUnsupported},
			{"X-ABLABEL", UnreadUnsupported},
		}},
	} {
		t.Run(tc.lines, func(t *testing.T) {
			e, err := ParseResourceEnvelope([]byte("BEGIN:VCARD\nVERSION:" + string(tc.version) + "\n" + tc.lines + "\nEND:VCARD\n"))
			require.NoError(t, err)
			got, unread, err := ReadCardDetails(tc.version, e.PropertyTree)
			require.NoError(t, err)
			for i := range got {
				assert.Contains(t, e.PropertyTree, got[i].Occurrence)
				got[i].Occurrence = PropertyOccurrence{}
			}
			assert.Equal(t, tc.want, got)
			assert.Equal(t, tc.unread, unread)
		})
	}
}
