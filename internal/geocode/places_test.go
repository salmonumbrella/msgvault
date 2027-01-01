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
		{Address{StreetAddress: "King City", CountryCode: "CA"}, "King City, Ontario, Canada"},
		{Address{Label: "Toronto, ON M5V 3A8, Canada"}, toronto},
		{Address{OriginalValue: "Lisbon, Portugal"}, "Lisbon, Lisbon, Portugal"},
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
