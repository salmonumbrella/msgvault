package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestCreateAndPublishContactGates(t *testing.T) {
	client := &daemonclient.Client{}
	people := daemonclient.NewPeopleBrowser(daemonclient.NewEngineAdapter(client))
	opts := ServeOptions{PersonCreator: people, PersonCardDAV: client, ContactIdentity: people, AllowProfileWrites: true, AllowCardDAVWrites: true, AutoPublishContactBook: 7, Families: &ArchiveFamilies{CardDAV: true}}
	visible := func(options ServeOptions, writes bool) bool {
		return slices.ContainsFunc(authorizedOperationCatalog(options, writes), func(d toolDefinition) bool { return d.name == ToolCreateAndPublishContact })
	}
	for _, disable := range []func(*ServeOptions){
		func(o *ServeOptions) { o.AllowCardDAVWrites = false },
		func(o *ServeOptions) { o.AllowProfileWrites = false },
		func(o *ServeOptions) { o.AutoPublishContactBook = 0 },
		func(o *ServeOptions) { o.AutoPublishContactBook = -1 },
		func(o *ServeOptions) { o.DelegatedOnly = true },
		func(o *ServeOptions) { o.legacyHTTP = true },
		func(o *ServeOptions) { o.PersonCreator = nil },
		func(o *ServeOptions) { o.ContactIdentity = nil },
		func(o *ServeOptions) { o.PersonCardDAV = nil },
		func(o *ServeOptions) { o.Families = &ArchiveFamilies{CardDAVSaved: true} },
	} {
		denied := opts
		disable(&denied)
		assert.False(t, visible(denied, true))
		assert.True(t, visible(opts, true))
		assert.False(t, visible(denied, true))
	}
	assert.False(t, visible(opts, false))
	assert.NotContains(t, toolsByName(t, rawListTools(t, opts, true)), ToolCreateAndPublishContact)
}

const contactBody = "BEGIN:VCARD\r\nVERSION:3.0\r\nUID:one\r\nFN:Alex Example\r\nTEL;TYPE=cell:+12025550123\r\nEND:VCARD\r\n"

func TestCreateAndPublishContactExactCard(t *testing.T) {
	matches := func(body string) bool { return matchesNewContact(body, "one", "Alex Example", "+12025550123") }
	require.True(t, matches(contactBody))
	for _, change := range [][2]string{
		{"VERSION:3.0", "VERSION:2.1"}, {"UID:one", "UID:other"}, {"FN:Alex", "FN:Other"},
		{"TYPE=cell", "TYPE=home"}, {"TYPE=cell", "TYPE=cell;PREF=1"}, {"TEL;", "item1.TEL;"},
		{"0123", "0124"}, {"FN:Alex Example\r\n", ""}, {"END:VCARD", "NOTE:private\r\nEND:VCARD"},
		{"END:VCARD", "FN:Alex Example\r\nEND:VCARD"}, {"END:VCARD", "END:VCARD\r\n" + contactBody},
	} {
		assert.False(t, matches(strings.Replace(contactBody, change[0], change[1], 1)), change)
	}
}

type boundContact struct {
	PersonCardDAVBackend

	person   store.Person
	approved bool
}

func (b *boundContact) CreatePerson(context.Context, store.PersonCreateInput) (*store.Person, error) {
	p := b.person
	return &p, nil
}
func (b *boundContact) PreviewCardDAVPublication(context.Context, int64) (*generated.CardDAVPublicationPreviewResponse, error) {
	b.person.CardDAVBindings = []store.CardDAVBinding{{RemoteUID: "one"}}
	return &generated.CardDAVPublicationPreviewResponse{PersonID: 1, AddressBook: generated.CardDAVAddressBookIdentityResponse{ID: 7}, Kind: "current", ReviewRequired: true, ApprovalToken: "private-token", Vcard: contactBody}, nil
}
func (b *boundContact) GetPersonIdentity(context.Context, int64) (*store.Person, error) {
	return &b.person, nil
}
func (b *boundContact) ApproveCardDAVPublication(context.Context, int64, string) (*generated.CardDAVPublicationResponse, error) {
	b.approved = true
	return nil, assert.AnError
}

func TestCreateAndPublishContactBindingBeforePreview(t *testing.T) {
	backend := &boundContact{person: store.Person{ID: 1, VCardUID: "one", Revision: 1}}
	h := &handlers{personCreator: backend, personCardDAV: backend, contactIdentity: backend, contactBookID: 7}
	result, err := h.createAndPublishContact(t.Context(), toolRequest{arguments: map[string]any{"name": "Alex Example", "phone": "+12025550123"}})
	require.NoError(t, err)
	assert.True(t, result.isError)
	assert.NotContains(t, result.text, "private-token")
	assert.NotEmpty(t, backend.person.CardDAVBindings)
	assert.False(t, backend.approved)
}
