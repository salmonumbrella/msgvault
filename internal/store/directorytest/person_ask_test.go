package directorytest

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

func TestListAskProfiles(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	person := storetest.CreateEnvelopePerson(t, st, "linked@example.com")
	for _, kind := range []store.PersonAddressKind{store.PersonAddressPostal, store.PersonAddressBirthPlace, store.PersonAddressDeathPlace} {
		a, err := st.AddPersonAddressContext(ctx, person.ID, store.PersonAddressInput{AddressKind: kind, OriginalValue: "Excluded", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser}})
		require.NoError(t, err)
		if kind == store.PersonAddressPostal {
			require.NoError(t, st.SupersedePersonAddressContext(ctx, person.ID, a.Envelope.ID, nil))
		}
	}
	for _, slug := range []string{store.AttributeSlugBirthplace, store.AttributeSlugReligion, store.AttributeSlugPolitics, store.AttributeSlugPersonality, store.AttributeSlugHowWeMet, store.AttributeSlugLocation} {
		_, err := st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{PersonID: person.ID, DefinitionSlug: slug, Value: store.AttributeValue{Type: store.AttributeValueText, Text: &slug}, Source: store.ProvenanceUser})
		require.NoError(t, err, slug)
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	assert.Equal(t, []string{"linked@example.com"}, profiles[0].Emails)
	assert.ElementsMatch(t, []store.AskField{{Field: "place", Label: "Location", Text: "location"}, {Field: "note", Label: "How we met", Text: "how_we_met"}}, profiles[0].Fields)
}

func TestListAskProfilesCurrentValues(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	p := storetest.CreateDirectoryPerson(t, st, "Alex Example", "alex@example.com", "Friends", "", "Northwind")
	env := store.ValueEnvelopeInput{Source: store.ProvenanceUser}
	former, err := st.AddPersonNameContext(ctx, p.ID, store.PersonNameInput{
		NameKind: store.PersonNameFormatted, Formatted: new("Former Name"), OriginalValue: "Former Name", Envelope: env,
	})
	require.NoError(t, err)
	require.NoError(t, st.SupersedePersonNameContext(ctx, p.ID, former.Envelope.ID, nil))
	phone, err := st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{
		AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550123", Envelope: env,
	})
	require.NoError(t, err)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, p.ID, phone.Envelope.ID, nil))
	_, err = st.AddPersonAddressContext(ctx, p.ID, store.PersonAddressInput{
		AddressKind: store.PersonAddressPostal, StreetAddress: new("123 Example Street"),
		Locality: new("Toronto"), Region: new("ON"), CountryName: new("Canada"), Envelope: env,
	})
	require.NoError(t, err)
	for _, current := range []bool{true, false} {
		name, location := "Current", "Lisbon"
		if !current {
			name, location = "Former", "Excluded"
		}
		org, err := st.CreateOrganizationContext(ctx, store.OrganizationInput{Name: name, Kind: store.OrganizationKindCompany})
		require.NoError(t, err)
		_, err = st.AddEmploymentContext(ctx, store.EmploymentInput{PersonID: p.ID, OrganizationID: org.ID,
			IsCurrent: &current, Location: &location, Role: new("Lead"), Title: new("Engineer"), Source: store.ProvenanceUser})
		require.NoError(t, err)
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	got := profiles[0]
	assert.Equal(t, []string{"Alex Example"}, got.Names)
	assert.Equal(t, []string{"alex@example.com"}, got.Emails)
	assert.Empty(t, got.Phones)
	assert.ElementsMatch(t, []store.AskField{
		{Field: "organization", Label: "Organization", Text: "Northwind"},
		{Field: "organization", Label: "Organization", Text: "Current"},
		{Field: "category", Label: "Category", Text: "Friends"},
		{Field: "place", Label: "Address", Text: "123 Example Street, Toronto, ON, Canada"},
		{Field: "place", Label: "Work location", Text: "Lisbon"},
		{Field: "title", Label: "Title", Text: "Engineer"},
		{Field: "title", Label: "Role", Text: "Lead"},
	}, got.Fields)
}
