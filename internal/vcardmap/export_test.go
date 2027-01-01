package vcardmap

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/vcard"
)

func TestRenderPersonVCardFiltersCopy(t *testing.T) {
	t.Parallel()
	guessed := store.ValueEnvelope{ID: 1, Source: store.ProvenanceExtraction}
	source := store.PersonVCardExport{DisplayNameSourceID: 1, Snapshot: store.PersonVCardSnapshot{
		Profile: store.PersonProfile{
			Person:        store.Person{ID: 1, VCardUID: "uid-alex", DisplayName: new("Guess")},
			Names:         []store.PersonName{{Envelope: guessed, NameKind: store.PersonNameFormatted, Formatted: new("Guess")}},
			ContactPoints: []store.PersonContactPoint{{Envelope: guessed, AddressKind: store.ContactAddressEmail, OriginalValue: "guess@example.com"}},
			Addresses:     []store.PersonAddress{{Envelope: guessed}},
			Dates:         []store.PersonDate{{Envelope: guessed}},
			Categories:    []store.PersonCategory{{Envelope: guessed}},
			Media:         []store.PersonMedia{{Envelope: guessed}},
		},
		Attributes: []store.PersonVCardAttribute{
			{Definition: store.AttributeDefinition{IsSensitive: true, VCardProperty: new("NOTE")}, Values: []store.PersonAttributeValue{
				{ID: 7, Source: store.ProvenanceUser, Value: store.AttributeValue{Type: store.AttributeValueText, Text: new("private text")}}}},
			{Definition: store.AttributeDefinition{VCardProperty: new("X-EXAMPLE")}, Values: []store.PersonAttributeValue{{Source: store.ProvenanceEnrichment}}},
		},
		Employments: []store.PersonVCardEmployment{
			{Employment: store.Employment{ID: 1, IsCurrent: true, IsPrimary: true, Title: new("Guessed job"), Source: store.ProvenanceEnrichment}},
			{Employment: store.Employment{ID: 2, IsCurrent: true, Title: new("Typed job"), Source: store.ProvenanceUser}, Organization: store.OrganizationProfile{Organization: store.Organization{Name: "Example Org"}}},
		},
		Relationships: []store.PersonRelationshipView{{Relationship: store.PersonRelationship{Source: store.ProvenanceExtraction}}},
	}}
	body, n, err := RenderPersonVCard(source)
	require.NoError(t, err)
	assert.Equal(t, 10, n)
	assert.Contains(t, string(body), "TITLE:Typed job")
	assert.Contains(t, string(body), "FN;DERIVED=true:Example Org")
	assert.NotContains(t, string(body), "Guess")
	assert.NotContains(t, string(body), "guess@example.com")
	assert.NotContains(t, string(body), "private text")
	assert.Equal(t, "Guess", *source.Snapshot.Profile.Person.DisplayName)
	assert.False(t, source.Snapshot.Employments[1].Employment.IsPrimary)
	assert.Equal(t, "Guessed job", *source.Snapshot.Employments[0].Employment.Title)
	assert.Equal(t, "private text", *source.Snapshot.Attributes[0].Values[0].Value.Text)
	assert.Equal(t, store.ProvenanceEnrichment, source.Snapshot.Attributes[1].Values[0].Source)
}

func loadExport(t *testing.T, st *store.Store, id int64) store.PersonVCardExport {
	t.Helper()
	var source *store.PersonVCardExport
	err := st.ExportPeopleVCardsContext(t.Context(), []int64{id}, func(e store.PersonVCardExport) error {
		source = &e
		return nil
	})
	require.NoError(t, err)
	require.NotNil(t, source)
	return *source
}

func TestRenderPersonVCardBoundAddress(t *testing.T) {
	t.Parallel()
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	id, err := st.EnsureParticipantContext(ctx, "alex@example.com", "", "example.com")
	require.NoError(t, err)
	person, _, err := st.CreatePersonFromParticipantContext(ctx, id)
	require.NoError(t, err)
	source := loadExport(t, st, person.ID)
	source.Snapshot.Profile.Person.DisplayName = nil
	body, n, err := RenderPersonVCard(source)
	require.NoError(t, err)
	assert.Zero(t, n)
	doc, err := vcard.Decode(bytes.NewReader(body))
	require.NoError(t, err)
	require.Len(t, doc.Cards, 1)
	assert.Contains(t, string(body), "VERSION:4.0")
	assert.Contains(t, string(body), "UID:"+person.VCardUID)
	assert.Contains(t, string(body), "EMAIL:alex@example.com")
	assert.Contains(t, string(body), "FN;DERIVED=true:alex@example.com")

	// A guess must not hide the same address on the bound participant.
	_, err = st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{
		AddressKind: store.ContactAddressEmail, OriginalValue: "alex@example.com",
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceExtraction},
	})
	require.NoError(t, err)
	source = loadExport(t, st, person.ID)
	body, n, err = RenderPersonVCard(source)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	assert.Contains(t, string(body), "EMAIL:alex@example.com")
}

func TestRenderPersonVCardPreferredContact(t *testing.T) {
	t.Parallel()
	st := testutil.NewTestStore(t)
	ctx := t.Context()
	person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Guessed name", Source: store.ProvenanceEnrichment})
	require.NoError(t, err)
	for _, tc := range []struct {
		kind  store.ContactAddressKind
		value string
		pref  int
	}{
		{store.ContactAddressPhone, "+12025550123", 1},
		{store.ContactAddressEmail, "second@example.com", 2},
		{store.ContactAddressEmail, "first@example.com", 1},
	} {
		_, err = st.AddPersonContactPointContext(ctx, person.ID, store.PersonContactPointInput{
			AddressKind: tc.kind, OriginalValue: tc.value, Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser, Pref: &tc.pref},
		})
		require.NoError(t, err)
		source := loadExport(t, st, person.ID)
		body, n, err := RenderPersonVCard(source)
		require.NoError(t, err)
		assert.Equal(t, 1, n)
		assert.Contains(t, string(body), "FN;DERIVED=true:"+tc.value)
		assert.NotContains(t, string(body), "Guessed name")
	}
}
