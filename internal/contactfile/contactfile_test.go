package contactfile_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/contactfile"
	"go.kenn.io/msgvault/internal/vcard"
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
	assert.Equal(t, "Renée", first.Name())
	assert.Equal(t, &vcard.Job{Organization: "Example Labs", Title: "Engineer"}, first.Details[1].Job)
	assert.Equal(t, "renee@example.com", first.Details[2].Value)
	assert.Equal(t, []string{"work"}, first.Details[2].Types)
	assert.Equal(t, "Hello", first.Details[3].Value)
	assert.Equal(t, "First Street, Example", first.Details[6].Value)
	assert.Equal(t, "Second Street, Example", first.Details[7].Value)
	assert.Equal(t, []vcard.UnreadDetail{{Property: "UID", Reason: "unsupported"}, {Property: "ORG", Reason: "unsupported"}, {Property: "BDAY", Reason: "unsupported"}}, r.Unread)
	assert.Equal(t, "Ada Example", r.Entries[1].Name())
	assert.Equal(t, "group_card", r.Entries[2].Skip)
	assert.Equal(t, "group_card", r.Entries[3].Skip)
	assert.Equal(t, "no_name", r.Entries[4].Skip)
	t.Run("missing middle BEGIN", func(t *testing.T) {
		got, err := contactfile.Parse(t.Context(), "vcard", strings.NewReader(`BEGIN:VCARD
VERSION:3.0
FN:Ada
END:VCARD
VERSION:3.0
FN:Broken
END:VCARD
BEGIN:VCARD
VERSION:3.0
FN:Ben
END:VCARD
`))
		require.NoError(t, err)
		require.Len(t, got.Entries, 3)
		assert.Equal(t, "Ada", got.Entries[0].Name())
		assert.Equal(t, "unreadable", got.Entries[1].Skip)
		assert.Equal(t, "Ben", got.Entries[2].Name())
	})
}

func TestParseGoogleCSV(t *testing.T) {
	r, err := contactfile.Parse(t.Context(), "google_csv", strings.NewReader("Name,Nickname\nRen\xe9e,Rae\n,Dee\n"))
	require.NoError(t, err)
	require.Len(t, r.Entries, 2)
	assert.Equal(t, "Renée", r.Entries[0].Name())
	assert.Equal(t, "Dee", r.Entries[1].Name())
	assert.Equal(t, []vcard.UnreadDetail{{Property: "nickname", Reason: "unsupported"}}, r.Unread)
	data := "\ufeffName,Phone 1 - Label,Phone 1 - Value\nAda,* Boat,+12025550100\n"
	r, err = contactfile.Parse(t.Context(), "google_csv", strings.NewReader(data))
	require.NoError(t, err)
	assert.Equal(t, vcard.ContentHash([]byte(data)), r.ContentSHA256)
	assert.Equal(t, []vcard.CardDetail{{Kind: vcard.DetailPhone, Value: "+12025550100", Label: "Boat", Pref: new(1)}}, r.Entries[0].Details[1:])
	t.Run("empty duplicate email column", func(t *testing.T) {
		got, err := contactfile.Parse(t.Context(), "google_csv", strings.NewReader("Name,Email 1 - Value,Email 1 - Value\nAda,ada@example.com,\n"))
		require.NoError(t, err)
		require.Len(t, got.Entries, 1)
		assert.Equal(t, []vcard.CardDetail{{Kind: vcard.DetailEmail, Value: "ada@example.com"}}, got.Entries[0].Details[1:])
	})
	for _, header := range []string{"First Name,Last Name,Organization Name,Email 1 - Label,Email 1 - Value", "Given Name,Family Name,Organization 1 - Name,E-mail 1 - Type,E-mail 1 - Value"} {
		r, err := contactfile.Parse(t.Context(), "google_csv", strings.NewReader("\ufeff"+header+",Address 1 - Formatted,Address 1 - Street,Address 1 - City,Address 1 - Type,Address 2 - Street,Address 2 - City,Address 2 - Label,Address 3 - Formatted\nAda,Example,,Work,ada@example.com ::: home@example.com,First ::: Second,One ::: Two,East ::: West,* Home,Third,Example,Boat,Fourth\n,,Example Co,,,\n"))
		require.NoError(t, err)
		require.Len(t, r.Entries, 2)
		assert.Equal(t, "Ada Example", r.Entries[0].Name())
		d := r.Entries[0].Details[1:]
		require.Len(t, d, 6)
		assert.Equal(t, []vcard.CardDetail{{Kind: vcard.DetailEmail, Value: "ada@example.com", Types: []string{"work"}}, {Kind: vcard.DetailEmail, Value: "home@example.com", Types: []string{"work"}}}, d[:2])
		assert.Equal(t, []string{"First", "Second", "Third, Example"}, []string{d[2].Value, d[3].Value, d[4].Value})
		assert.Equal(t, &vcard.PostalAddress{2: "One", 3: "East"}, d[2].Address)
		assert.Equal(t, &vcard.PostalAddress{2: "Two", 3: "West"}, d[3].Address)
		assert.Equal(t, []string{"home"}, d[2].Types)
		assert.Equal(t, new(1), d[2].Pref)
		assert.Equal(t, "Boat", d[4].Label)
		assert.Equal(t, &vcard.PostalAddress{2: "Fourth"}, d[5].Address)
		assert.Equal(t, "Example Co", r.Entries[1].Name())
	}
}

func TestParseLinkedIn(t *testing.T) {
	r, err := contactfile.Parse(t.Context(), "linkedin_csv", strings.NewReader("Notes:\nExample preamble.\n\nFirst Name,Last Name,URL,Email Address,Company,Position\nDan,Example,https://www.linkedin.com/in/dan-example/,dan@example.com,Example Co,Engineer\n"))
	require.NoError(t, err)
	require.Len(t, r.Entries, 1)
	e := r.Entries[0]
	assert.Equal(t, "Dan Example", e.Name())
	assert.Equal(t, "https://www.linkedin.com/in/dan-example", e.LinkedInURL)
	assert.Equal(t, &vcard.Job{Organization: "Example Co", Title: "Engineer"}, e.Details[1].Job)
}

func TestParseFacebook(t *testing.T) {
	for _, k := range []string{"friends_v2", "friends", "export"} {
		r, err := contactfile.Parse(t.Context(), "facebook_json", strings.NewReader(`{"`+k+`":[{"name":"Ren\u00c3\u00a9e","timestamp":100},{"name":""}]}`))
		require.NoError(t, err)
		require.Len(t, r.Entries, 2)
		assert.Equal(t, "Renée", r.Entries[0].Name())
		assert.Equal(t, "no_name", r.Entries[1].Skip)
	}
	t.Run("malformed friends", func(t *testing.T) {
		got, err := contactfile.Parse(t.Context(), "facebook_json", strings.NewReader(`{"friends_v2":[{"name":"Ada"},{"name":42},7]}`))
		require.NoError(t, err)
		require.Len(t, got.Entries, 3)
		assert.Equal(t, "Ada", got.Entries[0].Name())
		assert.Equal(t, "unreadable", got.Entries[1].Skip)
		assert.Equal(t, "unreadable", got.Entries[2].Skip)
	})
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
