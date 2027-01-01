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
		{Version40, "ADR:;;Street;Town;;;\nTITLE:Director\nORG:Example\nNOTE:Hello", []CardDetail{{Kind: DetailAddress, Value: "Street, Town", Address: &PostalAddress{2: "Street", 3: "Town"}}, {Kind: DetailJob, Job: &Job{"Example", "Director"}}, {Kind: DetailNote, Value: "Hello"}}, nil},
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
