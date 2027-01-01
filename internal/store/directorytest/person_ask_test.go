package directorytest

import (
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
	for _, slug := range []string{store.AttributeSlugBirthplace, store.AttributeSlugNotes, store.AttributeSlugHowWeMet, store.AttributeSlugLocation} {
		text := slug
		if slug == store.AttributeSlugLocation {
			text = "Rua Augusta, Lisbon"
		}
		if slug == store.AttributeSlugNotes {
			text = "natural\nwine"
		}
		_, err := st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{PersonID: person.ID, DefinitionSlug: slug, Value: store.AttributeValue{Type: store.AttributeValueText, Text: &text}, Source: store.ProvenanceUser})
		require.NoError(t, err, slug)
	}
	addAskAttributes(t, st, person.ID)
	profiles, err := st.ListAskProfilesContext(ctx, time.Now())
	require.NoError(t, err)
	require.Len(t, profiles, 2)
	require.Equal(t, person.ID, profiles[0].Summary.ID)
	// Search the holder alone so the target's exact name doesn't take precedence.
	profiles = profiles[:1]
	assert.Empty(t, peopleask.Starters(profiles, time.Now()))
	assert.Zero(t, peopleask.Ask("person", profiles, time.Now()).Total)
	assert.Equal(t, 1, peopleask.Ask(`"natural wine"`, profiles, time.Now()).Total)
	assert.Equal(t, []string{"linked@example.com"}, profiles[0].Emails)
	assert.ElementsMatch(t, []store.AskField{
		{Field: "place", Label: "Location", Text: "Rua Augusta, Lisbon"},
		{Field: "note", Label: "How we met", Text: "how_we_met"},
		{Field: "note", Label: "Notes", Text: "natural wine"},
		{Field: "attribute", Label: "Test mentor", Text: "Zelda"},
		{Field: "attribute", Label: "Test pastime", Text: "Kayaking"},
		{Field: "attribute", Label: "Test level", Text: "7"},
		{Field: "attribute", Label: "Test level", Text: "Expert"},
		{Field: "attribute", Label: "Test backup", Text: "backup@example.org"},
	}, profiles[0].Fields)
	for query, label := range map[string]string{"Zelda": "Test mentor", "Kayaking": "Test pastime", "Expert": "Test level", "7": "Test level", "backup@example.org": "Test backup"} {
		a := peopleask.Ask(query, profiles, time.Now())
		require.Len(t, a.Results, 1, query)
		assert.Equal(t, []peopleask.MatchedField{{Field: "attribute", Label: label, Segments: []peopleask.Segment{{Text: query, Match: true}}}}, a.Results[0].Matched)
	}
	assert.Zero(t, peopleask.Ask("Beginner", profiles, time.Now()).Total)
}

func addAskAttributes(t *testing.T, st *store.Store, id int64) {
	t.Helper()
	ctx := t.Context()
	target, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Zelda"})
	require.NoError(t, err)
	for _, slug := range []string{"pastime", "hidden", "private", "level", "backup", "mentor"} {
		d := storetest.PersonTextDefinition(slug)
		d.IsSearchable = slug != "hidden"
		d.IsSensitive = slug == "private"
		value := store.AttributeValue{Type: store.AttributeValueText, Text: new("Kayaking")}
		switch slug {
		case "mentor":
			d.FieldType, d.ValueType, d.RecordTarget = store.AttributeFieldPerson, store.AttributeValueRecordReference, new("person")
			value = store.AttributeValue{Type: d.ValueType, RecordType: d.RecordTarget, RecordID: &target.ID}
		case "backup":
			d.FieldType = store.AttributeFieldEmail
			value.Text = new("backup@example.org")
		case "level":
			d.FieldType, d.ValueType = store.AttributeFieldSelect, store.AttributeValueInteger
			d.Options = &store.AttributeOptions{Choices: []store.AttributeChoice{{Value: "7", Label: "Expert"}, {Value: "1", Label: "Beginner"}}}
			value = store.AttributeValue{Type: d.ValueType, Integer: new(int64(7))}
		}
		_, err := st.CreateAttributeDefinitionContext(ctx, d)
		require.NoError(t, err)
		_, err = st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{PersonID: id, DefinitionSlug: slug, Value: value, Source: store.ProvenanceUser})
		require.NoError(t, err)
	}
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
		AddressKind: store.PersonAddressPostal, CountryName: new("Italy"), FreeText: new("Turin"), CountryCode: new("IT"), Envelope: env,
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
	start, end := time.Now().Add(-2*time.Hour), time.Now().Add(-time.Hour)
	for kind, raw := range map[store.ContactAddressKind]string{store.ContactAddressEmail: "past@example.org", store.ContactAddressPhone: "+12025550124"} {
		_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{AddressKind: kind, OriginalValue: raw, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser, ActiveFrom: &start, ActiveUntil: &end}})
		require.NoError(t, err)
	}
	_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{
		AddressKind: store.ContactAddressPhone, OriginalValue: "+12025550125", Envelope: env,
	})
	require.NoError(t, err)
	for _, current := range []bool{true, false} {
		name, location := "Current", "1234 Main Way, Lisbon"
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
	assert.Equal(t, []string{"+12025550125"}, got.Phones)
	assert.ElementsMatch(t, []store.AskField{
		{Field: "organization", Label: "Organization", Text: "Northwind"},
		{Field: "organization", Label: "Organization", Text: "Current"},
		{Field: "category", Label: "Category", Text: "Friends"},
		{Field: "place", Label: "Address", Text: "Box 42, Suite 5, 123 Example Street, Toronto, ON, Canada, M5V 1A1", City: "Toronto"},
		{Field: "place", Label: "Address", Text: "Italy"},
		{Field: "place", Label: "Address", Text: "Turin"},
		{Field: "place", Label: "Work location", Text: "1234 Main Way, Lisbon"},
		{Field: "title", Label: "Title", Text: "Engineer"},
		{Field: "title", Label: "Role", Text: "Lead"},
	}, got.Fields)
	assert.Equal(t, []peopleask.Starter{
		{Text: "Who do I know in Toronto?", Kind: "place"},
		{Text: "Who works at Current?", Kind: "organization"},
		{Text: "Who works at Northwind?", Kind: "organization"},
		{Text: "Who is tagged Friends?", Kind: "category"},
	}, peopleask.Starters(profiles, time.Now()))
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
	assert.ElementsMatch(t, []store.AskField{
		{Field: "website", Label: "Website", Text: "https://example.org/gallery"},
		{Field: "chat", Label: "Chat name", Text: "xmpp:chatter@example.org"},
		{Field: "chat", Label: "Chat name", Text: "@Hiker"},
		{Field: "chat", Label: "Chat name", Text: "@Climber"},
		{Field: "chat", Label: "Chat name", Text: "@Observed"},
		{Field: "chat", Label: "Chat name", Text: "linkedhandle"},
	}, profiles[0].Fields)
}
