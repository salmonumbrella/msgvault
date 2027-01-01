package vcard

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadCardDetailsAddresses(t *testing.T) {
	for _, tc := range []struct {
		version Version
		lines   string
		want    []PostalAddress
	}{
		{
			version: Version40,
			lines: `item1.ADR;LABEL="Office^nAnnex";GEO="geo:1,2";TZ=UTC:Box;Suite;Lane\, East;City;State;12345;Land;Room 5` + "\r\n" +
				"item1.X-ABLabel:Other\r\nitem2.ADR:;;Lane;;;;\r\nITEM2.X-ABLabel:_$!<Office>!$_\r\nADR:;;;;;;\r\nADR;LABEL=Home:;;;;;;\r\n" +
				"ADR;GEO=invalid:;;Main Street;;;;\r\n",
			want: []PostalAddress{
				{Parts: [7]string{"Box", "Suite", "Lane, East", "City", "State", "12345", "Land"},
					ExtendedComponents: ";;;;;;;Room 5", Label: "Office\nAnnex", Geo: "geo:1,2", Timezone: "UTC"},
				{Parts: [7]string{2: "Lane"}, Label: "Office"},
				{Label: "Home"},
				{Parts: [7]string{2: "Main Street"}},
			},
		},
		{
			version: Version30,
			lines:   "ADR;GEO=invalid:;;;;;;\r\n",
		},
		{
			version: Version21,
			lines: "ADR;CHARSET=ISO-8859-1;ENCODING=QUOTED-PRINTABLE:;;Caf=E9;;;;\r\n" +
				"ADR;CHARSET=unknown;ENCODING=QUOTED-PRINTABLE:;;Caf=E9;;;;\r\n",
			want: []PostalAddress{{Parts: [7]string{2: "Café"}}},
		},
	} {
		t.Run(string(tc.version), func(t *testing.T) {
			card, err := ParseResourceEnvelope([]byte("BEGIN:VCARD\r\nVERSION:" + string(tc.version) + "\r\nFN:Ada\r\n" + tc.lines + "END:VCARD\r\n"))
			require.NoError(t, err)
			details, unread, err := ReadCardDetails(tc.version, card.PropertyTree)
			require.NoError(t, err)
			assert.Equal(t, []UnreadDetail{{Property: "ADR", Reason: UnreadValue}}, unread)
			require.Len(t, details, len(tc.want))
			for i, want := range tc.want {
				assert.Equal(t, DetailAddress, details[i].Kind)
				assert.Equal(t, &want, details[i].Address)
			}
			if tc.version == Version40 {
				assert.Equal(t, "item1", details[0].Occurrence.Identity.Group)
				padded := *details[0].Address
				padded.ExtendedComponents += ";;;"
				assert.True(t, padded.Same(*details[0].Address))
				assert.True(t, details[0].Address.Same(padded))
			}
		})
	}
}
