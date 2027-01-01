package vcard

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadCardDetailsAddresses(t *testing.T) {
	card, err := ParseResourceEnvelope([]byte("BEGIN:VCARD\r\nVERSION:4.0\r\nFN:Ada\r\n" +
		`item1.ADR;LABEL="Office^nAnnex";GEO="geo:1,2";TZ=UTC:Box;Suite;Lane\, East;City;State;12345;Land;Room 5` + "\r\n" +
		"item1.X-ABLabel:Other\r\nitem2.ADR:;;Lane;;;;\r\nITEM2.X-ABLabel:_$!<Office>!$_\r\nADR:;;;;;;\r\nADR;LABEL=Home:;;;;;;\r\nEND:VCARD\r\n"))
	require.NoError(t, err)
	details, unread, err := ReadCardDetails(Version40, card.PropertyTree)
	require.NoError(t, err)
	assert.Equal(t, []UnreadDetail{{Property: "ADR", Reason: UnreadValue}}, unread)
	require.Len(t, details, 3)
	assert.Equal(t, DetailAddress, details[0].Kind)
	assert.Equal(t, "item1", details[0].Occurrence.Identity.Group)
	assert.Equal(t, &PostalAddress{Parts: [7]string{"Box", "Suite", "Lane, East", "City", "State", "12345", "Land"},
		ExtendedComponents: ";;;;;;;Room 5", Label: "Office\nAnnex", Geo: "geo:1,2", Timezone: "UTC"}, details[0].Address)
	assert.Equal(t, "Office", details[1].Address.Label)
	assert.Equal(t, &PostalAddress{Label: "Home"}, details[2].Address)
}

func TestReadCardDetailsLegacyAddresses(t *testing.T) {
	card, err := ParseResourceEnvelope([]byte("BEGIN:VCARD\r\nVERSION:2.1\r\nFN:Ada\r\n" +
		"ADR;CHARSET=ISO-8859-1;ENCODING=QUOTED-PRINTABLE:;;Caf=E9;;;;\r\n" +
		"ADR;CHARSET=unknown;ENCODING=QUOTED-PRINTABLE:;;Caf=E9;;;;\r\nEND:VCARD\r\n"))
	require.NoError(t, err)
	details, unread, err := ReadCardDetails(Version21, card.PropertyTree)
	require.NoError(t, err)
	require.Len(t, details, 1)
	assert.Equal(t, "Café", details[0].Address.Parts[2])
	assert.Equal(t, []UnreadDetail{{Property: "ADR", Reason: UnreadValue}}, unread)
}
