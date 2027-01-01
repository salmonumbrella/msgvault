package directory_test

import (
	"bytes"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api/directory"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/vcard"
	"go.kenn.io/msgvault/internal/vcardmap"
)

const exportPath = directory.PeoplePath + "/vcards"

func TestExportPeopleVCards(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	create := func(name string) *store.Person {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name, Note: "private text"})
		require.NoError(t, err)
		return p
	}
	a, b := create("Alex Example"), create("Bea Example")
	for _, job := range []struct {
		title  string
		source store.Provenance
	}{{"Guessed job", store.ProvenanceEnrichment}, {"Typed job", store.ProvenanceUser}} {
		org, err := st.CreateOrganizationContext(ctx, store.OrganizationInput{Name: job.title + " employer"})
		require.NoError(t, err)
		employment, err := st.AddEmploymentContext(ctx, store.EmploymentInput{
			PersonID: a.ID, OrganizationID: org.ID, Title: &job.title, Source: job.source,
		})
		require.NoError(t, err)
		require.Equal(t, job.source == store.ProvenanceEnrichment, employment.IsPrimary)
	}
	for _, tc := range []struct {
		query  string
		people []*store.Person
	}{
		{fmt.Sprintf("?ids=%d", a.ID), []*store.Person{a}},
		{fmt.Sprintf("?ids=%d,%d", b.ID, a.ID), []*store.Person{b, a}},
		{"", []*store.Person{a, b}},
	} {
		rec := organizationRequest(t, srv, http.MethodGet, exportPath+tc.query, nil, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "text/vcard; charset=utf-8", rec.Header().Get("Content-Type"))
		assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
		assert.Regexp(t, `^attachment; filename="msgvault-people-\d{4}-\d{2}-\d{2}\.vcf"$`, rec.Header().Get("Content-Disposition"))
		assert.Equal(t, strconv.Itoa(len(tc.people)), rec.Header().Get("X-Msgvault-Cards-Written"))
		assert.Equal(t, strconv.Itoa(len(tc.people)+1), rec.Header().Get("X-Msgvault-Details-Omitted"))
		assert.Equal(t, "0", rec.Header().Get("X-Msgvault-People-Skipped"))
		assert.NotContains(t, rec.Body.String(), "private text")
		assert.NotContains(t, rec.Body.String(), "NOTE")
		assert.NotContains(t, rec.Body.String(), "Guessed job")
		doc, err := vcard.Decode(bytes.NewReader(rec.Body.Bytes()))
		require.NoError(t, err)
		require.Len(t, doc.Cards, len(tc.people))
		for i, p := range tc.people {
			body, err := vcard.Marshal(vcard.Document{Cards: []vcard.Card{doc.Cards[i]}})
			require.NoError(t, err)
			assert.Contains(t, string(body), "UID:"+p.VCardUID)
			assert.Contains(t, string(body), *p.DisplayName)
			if p.ID == a.ID {
				assert.Contains(t, string(body), "TITLE:Typed job")
			}
		}
	}
	snapshot, err := st.LoadPersonVCardSnapshotContext(ctx, a.ID)
	require.NoError(t, err)
	base, err := vcardmap.NewPersonEnvelope(a.VCardUID)
	require.NoError(t, err)
	card, err := vcardmap.ProjectPersonEnvelope(*snapshot, base)
	require.NoError(t, err)
	assert.Contains(t, string(card.StoredBody), "NOTE:private text")
	assert.Contains(t, string(card.StoredBody), "TITLE:Guessed job")
}

func TestExportPeopleVCardsDisplayNameOwner(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Alex Example", Source: store.ProvenanceEnrichment})
	require.NoError(t, err)
	for _, query := range []string{"", fmt.Sprintf("?ids=%d", person.ID)} {
		rec := organizationRequest(t, srv, http.MethodGet, exportPath+query, nil, "")
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Empty(t, rec.Body.String())
		assert.Equal(t, "1", rec.Header().Get("X-Msgvault-Details-Omitted"))
		assert.Equal(t, "1", rec.Header().Get("X-Msgvault-People-Skipped"))
	}
	// A separate inferred row with identical text does not own a typed display name.
	typed, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: *person.DisplayName})
	require.NoError(t, err)
	_, err = st.AddPersonNameContext(ctx, typed.ID, store.PersonNameInput{
		NameKind: store.PersonNameFormatted, Formatted: typed.DisplayName, OriginalValue: *typed.DisplayName,
		Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceEnrichment},
	})
	require.NoError(t, err)
	rec := organizationRequest(t, srv, http.MethodGet, fmt.Sprintf("%s?ids=%d", exportPath, typed.ID), nil, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Contains(t, rec.Body.String(), "Alex Example")
	assert.Equal(t, "0", rec.Header().Get("X-Msgvault-People-Skipped"))
}

func TestExportPeopleVCardsInvalidSelection(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	p, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Alex Example"})
	require.NoError(t, err)
	for _, query := range []string{"?id=7", "?ids[]=7", "?IDs=7"} {
		rec := organizationRequest(t, srv, http.MethodGet, exportPath+query, nil, "")
		assert.Equal(t, http.StatusBadRequest, rec.Code, query)
		assert.Contains(t, rec.Body.String(), "invalid_ids")
	}
	var ids []string
	for i := 1; i <= 501; i++ {
		ids = append(ids, strconv.Itoa(i))
	}
	for _, raw := range []string{"", "1&ids=2", "1,", "1,1", "0", "-1", "x", "%zz", strings.Join(ids, ",")} {
		rec := organizationRequest(t, srv, http.MethodGet, exportPath+"?ids="+raw, nil, "")
		assert.Equal(t, http.StatusBadRequest, rec.Code, raw)
		assert.NotContains(t, rec.Body.String(), "BEGIN:VCARD")
	}
	rec := organizationRequest(t, srv, http.MethodGet, fmt.Sprintf("%s?ids=%d,%d", exportPath, p.ID, p.ID+1), nil, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
	assert.Contains(t, rec.Body.String(), "person_not_found")
	assert.NotContains(t, rec.Body.String(), "BEGIN:VCARD")
	assert.Empty(t, rec.Header().Get("Content-Disposition"))
}

func TestExportPeopleVCardsUnmappedFields(t *testing.T) {
	t.Parallel()
	srv, st := newOrganizationTestServerWithStore(t)
	ctx := t.Context()
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Alex Example"})
	require.NoError(t, err)
	before, err := st.LoadPersonVCardSnapshotContext(ctx, p.ID)
	require.NoError(t, err)
	for _, field := range []struct {
		slug   string
		source store.Provenance
	}{
		{store.AttributeSlugReligion, store.ProvenanceUser},
		{store.AttributeSlugLocation, store.ProvenanceEnrichment},
		{store.AttributeSlugPronouns, store.ProvenanceUser},
	} {
		_, err := st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
			PersonID: p.ID, DefinitionSlug: field.slug, Source: field.source,
			Value: store.AttributeValue{Type: store.AttributeValueText, Text: new("unmapped text")},
		})
		require.NoError(t, err)
	}
	rec := organizationRequest(t, srv, http.MethodGet, exportPath, nil, "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "2", rec.Header().Get("X-Msgvault-Details-Omitted"))
	assert.NotContains(t, rec.Body.String(), "unmapped text")
	after, err := st.LoadPersonVCardSnapshotContext(ctx, p.ID)
	require.NoError(t, err)
	assert.Equal(t, before.Fingerprint, after.Fingerprint)
}
