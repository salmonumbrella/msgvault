package geocode

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocate(t *testing.T) {
	const toronto = "Toronto, Ontario, Canada"
	tests := []struct {
		address Address
		want    string
	}{
		{Address{Locality: "Toronto", Region: "ON", CountryCode: "CA"}, toronto},
		{Address{Locality: "Toronto", Region: "Ontario", CountryCode: "CAN"}, toronto},
		{Address{Locality: "Toronto", CountryName: "Canada"}, toronto},
		{Address{Locality: "London", Region: "Nova Scotia", CountryName: "Canada"}, ""},
		{Address{Locality: "London", Region: "Greater London", CountryCode: "UK"}, "London, England, United Kingdom"},
		{Address{Locality: "Paris", CountryName: "Atlantis"}, ""},
		{Address{Locality: "München"}, "Munich, Bavaria, Germany"},
		{Address{Locality: "Zurich"}, "Zürich, Zurich, Switzerland"},
		{Address{Locality: "Paris"}, "Paris, Île-de-France, France"},
		{Address{Locality: "Paris", CountryName: "Switzerland"}, ""},
		{Address{Locality: "Canada"}, ""},
		{Address{Locality: "USA"}, ""},
		{Address{Locality: "US"}, ""},
		{Address{Locality: "UK"}, ""},
		{Address{Locality: "Katy"}, ""},
		{Address{Locality: "Zion"}, ""},
		{Address{Locality: "LA"}, "Los Angeles, California, United States"},
		{Address{Locality: "Bangor", CountryName: "Wales"}, "Bangor, Wales, United Kingdom"},
		{Address{Locality: "Bangor", CountryName: "Northern Ireland"}, "Bangor, Northern Ireland, United Kingdom"},
		{Address{FreeText: "Home"}, ""},
		{Address{FreeText: "None"}, ""},
		{Address{FreeText: "350 Broadway"}, ""},
		{Address{FreeText: "123 Broadway, Boston, USA"}, "Boston, Massachusetts, United States"},
		{Address{FreeText: "5 Broadway, Cambridge, United Kingdom"}, "Cambridge, England, United Kingdom"},
		{Address{FreeText: "Exampleville, New York"}, ""},
		{Address{FreeText: "Exampleville, New York, USA"}, ""},
		{Address{FreeText: "12 Sample Road, Zzyzzyville, VIC 3000"}, ""},
		{Address{FreeText: "12 Sample Road, Zzyzzyville, QLD 4000"}, ""},
		{Address{FreeText: "12 Sample Road, Zzyzzyville, NY"}, ""},
		{Address{FreeText: "12 Sample Road\nLisbon\nPortugal"}, "Lisbon, Lisbon, Portugal"},
		{Address{FreeText: "12 Sample Road; Lisbon; Portugal"}, "Lisbon, Lisbon, Portugal"},
		{Address{FreeText: "Marbella, Málaga, Spain"}, ""},
		{Address{FreeText: "28801 Alcobendas, Madrid, Spain"}, ""},
		{Address{FreeText: "12 Example Road, 1100-001 Lisboa, Portugal"}, "Lisbon, Lisbon, Portugal"},
		{Address{FreeText: "75001 Paris, France"}, "Paris, Île-de-France, France"},
		{Address{FreeText: "Guildford, Surrey GU1 3AA, United Kingdom"}, "Guildford, England, United Kingdom"},
		{Address{FreeText: "Guildford, Surrey, England, UK"}, "Guildford, England, United Kingdom"},
		{Address{FreeText: "Tbilisi, Georgia"}, "Tbilisi, Tbilisi, Georgia"},
		{Address{FreeText: "Atlanta, Georgia"}, "Atlanta, Georgia, United States"},
		{Address{FreeText: "Perth, WA 6000"}, "Perth, Western Australia, Australia"},
		{Address{FreeText: "Seattle, WA 98101"}, "Seattle, Washington, United States"},
		{Address{FreeText: "123 Broadway, USA"}, "Broadway, Virginia, United States"},
		{Address{FreeText: "Austin TX"}, ""},
		{Address{FreeText: "Austin, TX"}, "Austin, Texas, United States"},
		{Address{FreeText: "1 Example Street, Singapore"}, ""},
		{Address{FreeText: "Singapore, Singapore"}, "Singapore, Singapore"},
		{Address{FreeText: "Remote"}, ""},
		{Address{FreeText: "Worldwide"}, ""},
		{Address{FreeText: "Anywhere"}, ""},
		{Address{FreeText: "Unknown"}, ""},
		{Address{FreeText: "Paris, Switzerland"}, ""},
		{Address{FreeText: "London, Nova Scotia"}, ""},
		{Address{FreeText: "London, Nova Scotia, Canada"}, ""},
		{Address{StreetAddress: "San Francisco, CA"}, "San Francisco, California, United States"},
		{Address{StreetAddress: "Toronto, CA"}, toronto},
		{Address{StreetAddress: "350 Fifth Avenue, New York, USA"}, "New York City, New York, United States"},
		{Address{StreetAddress: "Exampleville, Ontario"}, ""},
		{Address{StreetAddress: "Exampleville, Ontario, Canada"}, ""},
		{Address{StreetAddress: "King City", CountryCode: "CA"}, ""},
		{Address{StreetAddress: "Melbourne, VIC 3000"}, "Melbourne, Victoria, Australia"},
		{Address{StreetAddress: "12 Example Road, Guildford, Surrey GU1 3AA"}, ""},
		{Address{StreetAddress: "12 Example Road, Lisbon", FreeText: "Paris"}, ""},
		{Address{Locality: "Zaragoza"}, "Zaragoza, Aragon, Spain"},
		{Address{Locality: "Cancún"}, "Cancún, Quintana Roo, Mexico"},
		{Address{Locality: "Roma"}, ""},
		{Address{Locality: "Londres"}, ""},
		{Address{FreeText: "Prague, Czech Republic"}, "Prague, Prague, Czechia"},
		{Address{Locality: "London", CountryName: "Great Britain"}, "London, England, United Kingdom"},
		{Address{Locality: "London", CountryName: "England"}, "London, England, United Kingdom"},
		{Address{Locality: "Edinburgh", CountryName: "Scotland"}, "Edinburgh, Scotland, United Kingdom"},
		{Address{Locality: "Cardiff", CountryName: "Wales"}, "Cardiff, Wales, United Kingdom"},
		{Address{Locality: "Boston", CountryName: "U.S."}, "Boston, Massachusetts, United States"},
		{Address{Locality: "Boston", CountryName: "U.S.A."}, "Boston, Massachusetts, United States"},
		{Address{Locality: "LA", Region: "CA"}, "Los Angeles, California, United States"},
		{Address{Locality: "Bra"}, ""},
		{Address{Locality: "Singapore"}, "Singapore, Singapore"},
		{Address{Locality: "Luxembourg"}, "Luxembourg, Luxembourg, Luxembourg"},
		{Address{FreeText: "Singapore"}, ""},
		{Address{FreeText: "USA"}, ""},
		{Address{OriginalValue: "Lisbon, Portugal"}, "Lisbon, Lisbon, Portugal"},
		{Address{FreeText: "Toronto, Ontario, CA"}, toronto},
		{Address{FreeText: "Windsor, ON, CA"}, "Windsor, Ontario, Canada"},
		{Address{FreeText: "Richmond, BC, CA"}, "Richmond, British Columbia, Canada"},
		{Address{FreeText: "Salem, TN, IN"}, "Salem, Tamil Nadu, India"},
		{Address{FreeText: "Ontario, CA"}, "Ontario, California, United States"},
		{Address{FreeText: "123 Main St, Ontario, CA"}, "Ontario, California, United States"},
		{Address{FreeText: "London, CA"}, "London, California, United States"},
		{Address{FreeText: "123 Main St, New York, NY"}, "New York City, New York, United States"},
		{Address{Locality: "Mexico", Region: "NY"}, "Mexico, New York, United States"},
		{Address{Locality: "Lebanon", Region: "TN"}, "Lebanon, Tennessee, United States"},
		{Address{Locality: "Mexico"}, ""},
		{Address{Locality: "Panama"}, ""},
		{Address{Locality: "Guatemala"}, ""},
		{Address{Locality: "Mexico", CountryCode: "US"}, "Mexico, Missouri, United States"},
		{Address{FreeText: "Guatemala, Guatemala"}, "Guatemala City, Guatemala, Guatemala"},
		{Address{StreetAddress: "12 Example Road, Lisbon", CountryName: "Portugal"}, "Lisbon, Lisbon, Portugal"},
		{Address{StreetAddress: "12 Example Road, Austin", Region: "TX"}, "Austin, Texas, United States"},
		{Address{StreetAddress: "Lisbon", CountryName: "Portugal"}, ""},
		{Address{StreetAddress: "Home", CountryName: "Canada"}, ""},
		{Address{StreetAddress: "350 Broadway", CountryCode: "US"}, ""},
		{Address{FreeText: "Example Hall, San Jose, CA"}, "San Jose, California, United States"},
		{Address{FreeText: "Example Hall, Santa Cruz, CA"}, "Santa Cruz, California, United States"},
	}
	var addresses []Address
	for _, tt := range tests {
		addresses = append(addresses, tt.address)
	}
	places, err := Locate(addresses)
	require.NoError(t, err)
	require.Len(t, places, len(tests))
	for i, tt := range tests {
		assert.Equal(t, tt.want, places[i].Label, "%+v", tt.address)
	}
}

func TestSearch(t *testing.T) {
	places, err := Search("king city, ontario")
	require.NoError(t, err)
	require.NotEmpty(t, places)
	assert.Equal(t, Place{"King City, Ontario, Canada", 43.92856, -79.52694}, places[0])
	places, err = Search("Toronto, CA")
	require.NoError(t, err)
	require.NotEmpty(t, places)
	assert.Equal(t, "Toronto, Ontario, Canada", places[0].Label)
	places, err = Search("san")
	require.NoError(t, err)
	require.Len(t, places, 5)
	// San is also an alias for San Diego. Even the smallest exact
	// match ranks above the far more populous prefix match.
	assert.Equal(t, []string{
		"San Diego, California, United States", "San, Ségou, Mali",
		"San, Savanes District, Ivory Coast", "San, Yangon, Myanmar",
		"Shanghai, Shanghai, China",
	}, []string{places[0].Label, places[1].Label, places[2].Label, places[3].Label, places[4].Label})
	places, err = Search("lisb, Portugal")
	require.NoError(t, err)
	require.NotEmpty(t, places)
	assert.Equal(t, "Lisbon, Lisbon, Portugal", places[0].Label)
}
