package directorytest

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/peopleask"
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
	_, err = st.AddPersonNameContext(ctx, p.ID, store.PersonNameInput{
		NameKind: store.PersonNameStructured, GivenName: new("Sam"), FamilyName: new("Sample"), Envelope: env,
	})
	require.NoError(t, err)
	_, err = st.AddPersonAddressContext(ctx, p.ID, store.PersonAddressInput{
		AddressKind: store.PersonAddressPostal, Locality: new("Porto"), CountryCode: new("PT"), Envelope: env,
	})
	require.NoError(t, err)
	phone, err := st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{
		AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550123", Envelope: env,
	})
	require.NoError(t, err)
	require.NoError(t, st.SupersedePersonContactPointContext(ctx, p.ID, phone.Envelope.ID, nil))
	_, err = st.AddPersonAddressContext(ctx, p.ID, store.PersonAddressInput{
		AddressKind: store.PersonAddressPostal, PostOfficeBox: new("Box 42"), ExtendedAddress: new("Suite 5"),
		StreetAddress: new("123 Example Street"), PostalCode: new("M5V 1A1"),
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
	assert.ElementsMatch(t, []string{"Alex Example", "Sample", "Sam Sample"}, got.Names)
	assert.Equal(t, []string{"alex@example.com"}, got.Emails)
	assert.Empty(t, got.Phones)
	assert.ElementsMatch(t, []store.AskField{
		{Field: "organization", Label: "Organization", Text: "Northwind"},
		{Field: "organization", Label: "Organization", Text: "Current"},
		{Field: "category", Label: "Category", Text: "Friends"},
		{Field: "place", Label: "Address", Text: "Box 42, Suite 5, 123 Example Street, Toronto, ON, Canada, M5V 1A1"},
		{Field: "place", Label: "Address", Text: "Porto"},
		{Field: "place", Label: "Country code", Text: "PT"},
		{Field: "place", Label: "Work location", Text: "Lisbon"},
		{Field: "title", Label: "Title", Text: "Engineer"},
		{Field: "title", Label: "Role", Text: "Lead"},
	}, got.Fields)
	for _, part := range []string{"Box 42", "Suite 5", "123 Example Street", "Toronto", "ON", "Canada", "M5V 1A1"} {
		a := peopleask.Ask("in "+part, profiles, time.Now())
		require.Len(t, a.Results, 1, part)
		assert.Equal(t, p.ID, a.Results[0].Person.ID)
		require.Len(t, a.Results[0].Matched, 1)
		assert.Contains(t, a.Results[0].Matched[0].Segments, peopleask.Segment{Text: part, Match: true})
	}
}

func TestListAskProfilesRelationships(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	alex, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Alex"})
	require.NoError(t, err)
	bob, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Bob"})
	require.NoError(t, err)
	for _, end := range []*store.PartialDate{nil, {Year: new(2020)}} {
		_, err := st.AddPersonRelationshipContext(ctx, store.PersonRelationshipInput{
			SourcePersonID: alex.ID, TargetPersonID: bob.ID, TypeSlug: "friend", EndDate: end, Source: store.ProvenanceUser, Actor: "user"})
		require.NoError(t, err)
	}
	for _, name := range []string{"Casey", "Rejected"} {
		r, err := st.ResolveRelatedValueContext(ctx, store.RelatedImport{PersonID: alex.ID, RawValue: name, RawType: "friend", ValueKind: store.RelatedValueKindText, Source: store.ProvenanceVCardImport, Actor: "system"})
		require.NoError(t, err)
		if name == "Rejected" {
			require.NotNil(t, r.Review)
			_, err = st.RejectRelationshipReviewContext(ctx, r.Review.ID, "user")
			require.NoError(t, err)
		}
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, profiles, 2)
	assert.ElementsMatch(t, []store.AskField{{Field: "related", Label: "Related person", Text: "Bob"}, {Field: "related", Label: "Related person", Text: "Casey"}}, profiles[0].Fields)
	assert.Equal(t, []store.AskField{{Field: "related", Label: "Related person", Text: "Alex"}}, profiles[1].Fields)
	a := peopleask.Ask("Casey", profiles, time.Now())
	require.Len(t, a.Results, 1)
	assert.Equal(t, alex.ID, a.Results[0].Person.ID)
	assert.Equal(t, []peopleask.MatchedField{{Field: "related", Label: "Related person", Segments: []peopleask.Segment{{Text: "Casey", Match: true}}}}, a.Results[0].Matched)
}

func TestListAskProfilesWebAndChat(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	id, err := st.EnsureParticipantByIdentifier("reddit", "linkedhandle", "Alex")
	require.NoError(t, err)
	hash, err := st.EnsureParticipantByIdentifier("whatsapp_txt", "opaquehash", "Alex")
	require.NoError(t, err)
	_, err = st.LinkParticipants(id, hash)
	require.NoError(t, err)
	p, _, err := st.CreatePersonFromParticipantContext(ctx, id)
	require.NoError(t, err)
	env := store.ValueEnvelopeInput{Source: store.ProvenanceUser}
	_, err = st.RecordContactObservationContext(ctx, id, store.ParticipantContactObservationInput{
		AddressKind: store.ContactAddressUsername, ServiceSlug: new("x"), OriginalValue: "@Observed", Envelope: env})
	require.NoError(t, err)
	for kind, value := range map[store.ContactAddressKind]string{
		store.ContactAddressURL: "https://example.org/gallery", store.ContactAddressIMPP: "xmpp:chatter@example.org",
		store.ContactAddressUsername: "@Hiker", store.ContactAddressSocial: "@Climber",
	} {
		for _, raw := range []string{value, value + "former"} {
			point, err := st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: kind, OriginalValue: raw, Envelope: env})
			require.NoError(t, err)
			if raw != value {
				require.NoError(t, st.SupersedePersonContactPointContext(ctx, p.ID, point.Envelope.ID, nil))
			}
		}
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, profiles, 1)
	assert.Zero(t, peopleask.Ask("opaquehash", profiles, time.Now()).Total)
	assert.Len(t, profiles[0].Fields, 6)
	for _, term := range []string{"gallery", "chatter", "Hiker", "Climber", "Observed", "linkedhandle"} {
		a := peopleask.Ask(term, profiles, time.Now())
		require.Len(t, a.Results, 1, term)
		require.Len(t, a.Results[0].Matched, 1)
		m := a.Results[0].Matched[0]
		if term == "gallery" {
			assert.Equal(t, "Website", m.Label)
		} else {
			assert.Equal(t, "Chat name", m.Label)
		}
		assert.Contains(t, m.Segments, peopleask.Segment{Text: term, Match: true})
	}
}

func TestListAskProfilesLinkedEmail(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	p := storetest.CreateEnvelopePerson(t, st, "writer@example.org")
	storetest.CreateEnvelopePerson(t, st, "other@example.net")
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	for _, query := range []string{"writer@example.org", "EXAMPLE.ORG"} {
		page, err := st.DirectoryPeoplePageContext(ctx, store.DirectoryPeopleQuery{Address: query})
		require.NoError(t, err)
		require.Equal(t, []int64{p.ID}, storetest.DirectoryPersonIDs(page.People))
		a := peopleask.Ask(query, profiles, time.Now())
		require.Len(t, a.Results, 1, query)
		assert.Equal(t, page.People[0].ID, a.Results[0].Person.ID)
		require.Len(t, a.Results[0].Matched, 1)
		m := a.Results[0].Matched[0]
		assert.Equal(t, "Email", m.Label)
		assert.Contains(t, m.Segments, peopleask.Segment{Text: strings.ToLower(query), Match: true})
	}
}

func TestListAskProfilesOrganizationFilter(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	org := storetest.MustOrganization(t, st, "Café North")
	for name, current := range map[string]bool{"Alex": true, "Sam": false} {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
		_, err = st.AddEmploymentContext(ctx, store.EmploymentInput{PersonID: p.ID, OrganizationID: org.ID, IsCurrent: &current, Source: store.ProvenanceUser})
		require.NoError(t, err)
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	page, err := st.DirectoryPeoplePageContext(ctx, store.DirectoryPeopleQuery{OrganizationID: org.ID, Organization: "CAFE   North"})
	require.NoError(t, err)
	require.Len(t, page.People, 1)
	for _, query := range []string{`organization:"CAFE   North"`, "Who works at cafe north?"} {
		a := peopleask.Ask(query, profiles, time.Now())
		require.Len(t, a.Results, 1, query)
		assert.Equal(t, page.People[0].ID, a.Results[0].Person.ID)
	}
}

func TestListAskProfilesCustomFields(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	id := storetest.NewPerson(t, st)
	for _, slug := range []string{"pastime", "hidden", "private", "level", "backup"} {
		d := storetest.PersonTextDefinition(slug)
		d.IsSearchable = slug != "hidden"
		d.IsSensitive = slug == "private"
		value := store.AttributeValue{Type: store.AttributeValueText, Text: new("Kayaking")}
		if slug == "backup" {
			d.FieldType = store.AttributeFieldEmail
			value.Text = new("backup@example.org")
		}
		if slug == "level" {
			d.FieldType, d.ValueType = store.AttributeFieldSelect, store.AttributeValueInteger
			d.Options = &store.AttributeOptions{Choices: []store.AttributeChoice{{Value: "7", Label: "Expert"}, {Value: "1", Label: "Beginner"}}}
			value = store.AttributeValue{Type: d.ValueType, Integer: new(int64(7))}
		}
		_, err := st.CreateAttributeDefinitionContext(ctx, d)
		require.NoError(t, err)
		_, err = st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{PersonID: id, DefinitionSlug: slug, Value: value, Source: store.ProvenanceUser})
		require.NoError(t, err)
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	for query, label := range map[string]string{"Kayaking": "Test pastime", "Expert": "Test level", "7": "Test level", "backup@example.org": "Test backup"} {
		a := peopleask.Ask(query, profiles, time.Now())
		require.Len(t, a.Results, 1, query)
		assert.Equal(t, []peopleask.MatchedField{{Field: "attribute", Label: label, Segments: []peopleask.Segment{{Text: query, Match: true}}}}, a.Results[0].Matched)
	}
	assert.Zero(t, peopleask.Ask("Beginner", profiles, time.Now()).Total)
}

func TestListAskProfilesMissingContacts(t *testing.T) {
	st := storetest.New(t).Store
	ctx := t.Context()
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Pat"})
	require.NoError(t, err)
	start, end := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	for kind, raw := range map[store.ContactAddressKind]string{store.ContactAddressEmail: "past@example.org", store.ContactAddressPhone: "+12025550124"} {
		_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: kind, OriginalValue: raw, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser, ActiveFrom: &start, ActiveUntil: &end}})
		require.NoError(t, err)
	}
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	for _, query := range []string{"Who is missing an email address?", "Who is missing a phone number?", "Who has no email?", "Who has no phone number?"} {
		a := peopleask.Ask(query, profiles, time.Now())
		require.Len(t, a.Results, 1, query)
		assert.Equal(t, p.ID, a.Results[0].Person.ID)
	}
}
