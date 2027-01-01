package contactfile_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/store"
)

func TestParseVCard(t *testing.T) {
	r, err := contactfile.Parse(t.Context(), "vcard", strings.NewReader(`BEGIN:VCARD
VERSION:2.1
FN;CHARSET=UTF-8;ENCODING=QUOTED-PRINTABLE:Ren=C3=A9e
UID:example-1
ORG:Example Labs;Research
TITLE:Engineer
EMAIL;TYPE=WORK:renee@example.com
NOTE:Hello
NOTE:Other
TITLE:Director
ORG:Other Co
ADR:;;First Street;Example;;;
ADR:;;Second Street;Example;;;
BDAY:20000101
END:VCARD
BEGIN:VCARD
VERSION:3.0
N:Example;Ada;;;
END:VCARD
BEGIN:VCARD
VERSION:4.0
KIND:group
FN:Friends
END:VCARD
BEGIN:VCARD
VERSION:3.0
X-ADDRESSBOOKSERVER-KIND:group
FN:Family
END:VCARD
BEGIN:VCARD
VERSION:4.0
ORG:Nameless Co
EMAIL:none@example.com
END:VCARD
`))
	require.NoError(t, err)
	require.Len(t, r.Entries, 5)
	first := r.Entries[0]
	assert.Equal(t, "vcard-uid:example-1", first.ExternalKey)
	assert.Equal(t, "Renée", first.Person.Name)
	assert.Equal(t, "Example Labs", first.Person.Org)
	assert.Equal(t, "Engineer", first.Person.Title)
	assert.Equal(t, "Hello", first.Person.Note)
	assert.Equal(t, []string{"First Street, Example", "Second Street, Example"}, first.Addresses)
	assert.Equal(t, []store.PersonCreateContact{{Value: "renee@example.com", Type: "work"}}, first.Person.Emails)
	assert.Equal(t, map[string]int{"ORG": 2, "NOTE": 1, "TITLE": 1, "BDAY": 1}, r.Omitted)
	assert.Equal(t, "Ada Example", r.Entries[1].Person.Name)
	assert.Equal(t, "group_card", r.Entries[2].Skip)
	assert.Equal(t, "group_card", r.Entries[3].Skip)
	assert.Equal(t, "no_name", r.Entries[4].Skip)
}

func TestParseGoogleCSV(t *testing.T) {
	r, err := contactfile.Parse(t.Context(), "google_csv", strings.NewReader("Name,Nickname\nRen\xe9e,Rae\n,Dee\n"))
	require.NoError(t, err)
	require.Len(t, r.Entries, 2)
	assert.Equal(t, "Renée", r.Entries[0].Person.Name)
	assert.Equal(t, "Dee", r.Entries[1].Person.Name)
	assert.Equal(t, 1, r.Omitted["nickname"])

	r, err = contactfile.Parse(t.Context(), "google_csv", strings.NewReader("Name,Organization Name\nA|B,C\nA,B|C\n"))
	require.NoError(t, err)
	require.Len(t, r.Entries, 2)
	assert.NotEqual(t, r.Entries[0].ExternalKey, r.Entries[1].ExternalKey)

	for _, header := range []string{"First Name,Last Name,Organization Name,Email 1 - Label,Email 1 - Value", "Given Name,Family Name,Organization 1 - Name,E-mail 1 - Type,E-mail 1 - Value"} {
		r, err := contactfile.Parse(t.Context(), "google_csv", strings.NewReader("\ufeff"+header+",Address 1 - Formatted,Address 2 - Street,Address 2 - City\nAda,Example,,Work,ada@example.com ::: home@example.com,First ::: Second,Third,Example\n,,Example Co,,,\n"))
		require.NoError(t, err)
		require.Len(t, r.Entries, 2)
		assert.Equal(t, "Ada Example", r.Entries[0].Person.Name)
		assert.Equal(t, []store.PersonCreateContact{{Value: "ada@example.com", Type: "work"}, {Value: "home@example.com", Type: "work"}}, r.Entries[0].Person.Emails)
		assert.Equal(t, []string{"First", "Second", "Third, Example"}, r.Entries[0].Addresses)
		assert.Equal(t, "Example Co", r.Entries[1].Person.Name)
	}
}

func TestParseLinkedIn(t *testing.T) {
	r, err := contactfile.Parse(t.Context(), "linkedin_csv", strings.NewReader("Notes:\nExample preamble.\n\nFirst Name,Last Name,URL,Email Address,Company,Position\nDan,Example,https://www.linkedin.com/in/dan-example/,dan@example.com,Example Co,Engineer\n"))
	require.NoError(t, err)
	require.Len(t, r.Entries, 1)
	e := r.Entries[0]
	assert.Equal(t, "Dan Example", e.Person.Name)
	assert.Equal(t, "https://www.linkedin.com/in/dan-example", e.LinkedInURL)
	assert.Equal(t, "linkedin:"+e.LinkedInURL, e.ExternalKey)
	assert.Equal(t, "Example Co", e.Person.Org)
	assert.Equal(t, "Engineer", e.Person.Title)
}

func TestParseFacebook(t *testing.T) {
	for _, k := range []string{"friends_v2", "friends", "export"} {
		r, err := contactfile.Parse(t.Context(), "facebook_json", strings.NewReader(`{"`+k+`":[{"name":"Ren\u00c3\u00a9e","timestamp":100},{"name":""}]}`))
		require.NoError(t, err)
		require.Len(t, r.Entries, 2)
		assert.Equal(t, "Renée", r.Entries[0].Person.Name)
		assert.Equal(t, "no_name", r.Entries[1].Skip)
	}
}

func TestParseLimits(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  error
	}{
		{"Name\n", contactfile.ErrNoEntries},
		{strings.Repeat("a", contactfile.MaxImportBytes+1), contactfile.ErrTooLarge},
		{"Name\n" + strings.Repeat("Ada\n", contactfile.MaxImportEntries+1), contactfile.ErrTooManyEntries},
	} {
		_, err := contactfile.Parse(t.Context(), "google_csv", strings.NewReader(tc.input))
		require.ErrorIs(t, err, tc.want)
	}
}
