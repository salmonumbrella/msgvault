package carddav

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/vcard"
)

func TestCardDAVServeReviewScope(t *testing.T) {
	ctx := t.Context()
	fixture := &mutationFixture{}
	svc, st, id, _ := seededMutationService(t, fixture)
	appendInferenceReviewNote(t, st, id, "First detail")
	provider, err := svc.PreviewPublication(ctx, id)
	require.NoError(t, err)
	local, err := ReviewExport(ctx, st, id, false, "")
	require.NoError(t, err)
	assert.NotEqual(t, provider.ApprovalToken, local.ApprovalToken)
	_, err = ReviewExport(ctx, st, id, true, provider.ApprovalToken)
	require.ErrorIs(t, err, store.ErrCardDAVReviewStale)
	require.ErrorIs(t, svc.PublishReviewedPerson(ctx, id, local.ApprovalToken), store.ErrCardDAVReviewStale)
	assert.Zero(t, fixture.puts)
	require.NoError(t, svc.PublishReviewedPerson(ctx, id, provider.ApprovalToken))
	_, err = ReviewExport(ctx, st, id, true, "")
	require.ErrorIs(t, err, store.ErrCardDAVReviewStale)
	local, err = ReviewExport(ctx, st, id, false, "")
	require.NoError(t, err)
	_, err = ReviewExport(ctx, st, id, true, local.ApprovalToken)
	require.NoError(t, err)
	before, err := bookTag(ctx, st)
	require.NoError(t, err)
	appendInferenceReviewNote(t, st, id, "Later detail")
	after, err := bookTag(ctx, st)
	require.NoError(t, err)
	assert.NotEqual(t, before, after)
	assert.Equal(t, vcard.ContentHash(nil), after)
	_, err = ReviewExport(ctx, st, id, true, local.ApprovalToken)
	require.ErrorIs(t, err, store.ErrCardDAVReviewStale)
}

func TestCardDAVServeReadBook(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Renée Example"})
	require.NoError(t, err)
	_, err = st.RetirePersonUIDAliasContext(ctx, "old +%?#", &person.ID, "merge")
	require.NoError(t, err)
	preview, err := ReviewExport(ctx, st, person.ID, false, "")
	require.NoError(t, err)
	require.Contains(t, preview.VCard, "VERSION:3.0\r\n")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeDAV(w, r, st, &url.URL{Scheme: "http", Host: r.Host})
	}))
	t.Cleanup(server.Close)
	discovery, err := Discover(ctx, newFixtureClient(t, server.URL, "test", "reader"), server.URL+davRoot)
	require.NoError(t, err)
	require.Len(t, discovery.Books, 1)
	assert.Equal(t, peoplePath, discovery.Books[0].URL.Path)
	request := func(method, path, depth, etag string, body []byte, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "https://reader.example"+path, bytes.NewReader(body))
		if depth != "" {
			r.Header.Set("Depth", depth)
		}
		if etag != "" {
			r.Header.Set("If-None-Match", etag)
		}
		w := httptest.NewRecorder()
		ServeDAV(w, r, st, &url.URL{Scheme: "https", Host: r.Host})
		require.Equal(t, status, w.Code, w.Body.String())
		return w
	}
	path := cardPath(person.VCardUID)
	alias := cardPath("old +%?#")
	request("GET", path, "", "", nil, 404)
	_, err = ReviewExport(ctx, st, person.ID, true, preview.ApprovalToken)
	require.NoError(t, err)
	get := request("GET", path, "", "", nil, 200)
	assert.Equal(t, preview.VCard, get.Body.String())
	tag := get.Header().Get("ETag")
	assert.Equal(t, vcard.ETagForBody(get.Body.Bytes()), tag)
	assert.Equal(t, tag, request("GET", alias, "", "", nil, 200).Header().Get("ETag"))
	assert.Empty(t, request("HEAD", path, "", "", nil, 200).Body.String())
	request("GET", path, "", tag, nil, 304)
	parse := func(w *httptest.ResponseRecorder) []MultiStatusResponse {
		t.Helper()
		ms, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
		require.NoError(t, err, w.Body.String())
		return ms.Responses
	}
	props := []PropertyName{GetETagProperty, AddressDataProperty}
	multi, err := AddressbookMultigetBody(props, []string{"https://reader.example" + path, alias, peoplePath + "missing.vcf"})
	require.NoError(t, err)
	rows := parse(request("REPORT", peoplePath, "1", "", multi, 207))
	require.Len(t, rows, 3)
	for _, row := range rows[:2] {
		require.Len(t, row.PropStats, 1)
		assert.Equal(t, preview.VCard, row.PropStats[0].Properties.AddressData)
		assert.Equal(t, tag, row.PropStats[0].Properties.GetETag)
	}
	assert.Equal(t, 404, rows[2].StatusCode)
	query, err := AddressbookQueryBody(props)
	require.NoError(t, err)
	rows = parse(request("REPORT", peoplePath, "1", "", query, 207))
	require.Len(t, rows, 1)
	assert.Equal(t, path, rows[0].Href)
	assert.Equal(t, preview.VCard, rows[0].PropStats[0].Properties.AddressData)
	find, err := PropfindBody([]PropertyName{ResourceTypeProperty, dav("unknown")})
	require.NoError(t, err)
	rows = parse(request("PROPFIND", peoplePath, "0", "", find, 207))
	require.Len(t, rows, 1)
	require.Len(t, rows[0].PropStats, 2)
	assert.Equal(t, 404, rows[0].PropStats[1].StatusCode)
	require.Len(t, parse(request("PROPFIND", peoplePath, "1", "", find, 207)), 2)
	request("PROPFIND", peoplePath, "infinity", "", find, 403)
	collectionTag := func() string {
		w := request("PROPFIND", peoplePath, "0", "", []byte(`<propfind xmlns="DAV:"><prop><getctag xmlns="http://calendarserver.org/ns/"/></prop></propfind>`), 207)
		expected, err := bookTag(ctx, st)
		require.NoError(t, err)
		assert.Contains(t, w.Body.String(), expected)
		return expected
	}
	first := collectionTag()
	_, err = ReviewExport(ctx, st, person.ID, true, preview.ApprovalToken)
	require.NoError(t, err)
	assert.Equal(t, first, collectionTag())
	_, err = st.UpdatePersonDisplayNameContext(ctx, person.ID, person.Revision, new("Updated Example"))
	require.NoError(t, err)
	assert.NotEqual(t, tag, request("GET", path, "", "", nil, 200).Header().Get("ETag"))
	changed := collectionTag()
	assert.NotEqual(t, first, changed)
	require.NoError(t, st.DisableCardDAVExport(ctx, person.ID))
	assert.NotEqual(t, changed, collectionTag())
	request("GET", alias, "", "", nil, 404)
	request("PROPFIND", path, "0", "", nil, 404)
	assert.Empty(t, parse(request("REPORT", peoplePath, "1", "", query, 207)))
	for _, row := range parse(request("REPORT", peoplePath, "1", "", multi, 207)) {
		assert.Equal(t, 404, row.StatusCode)
	}
}

func TestCardDAVServeQueryFilters(t *testing.T) {
	body := []byte("BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Renée Example\r\nEMAIL;TYPE=WORK:reader@example.test\r\nEND:VCARD\r\n")
	parse := func(filter string) (davRequest, error) {
		return parseDAVRequest(strings.NewReader(`<addressbook-query xmlns="urn:ietf:params:xml:ns:carddav"><prop xmlns="DAV:"><getetag/></prop>`+filter+`<limit><nresults>2</nresults></limit></addressbook-query>`), true, &url.URL{})
	}
	for _, tc := range []struct {
		filter string
		want   bool
	}{
		{`<filter test="allof"><prop-filter name="fn"><text-match match-type="starts-with">RENÉE</text-match></prop-filter><prop-filter name="tel"><is-not-defined/></prop-filter></filter>`, true},
		{`<filter><prop-filter name="email" test="allof"><param-filter name="type"><text-match match-type="equals">work</text-match></param-filter><text-match match-type="ends-with">.test</text-match></prop-filter></filter>`, true},
		{`<filter><prop-filter name="FN"><text-match collation="i;octet">renée</text-match></prop-filter></filter>`, false},
		{`<filter><prop-filter name="EMAIL"><text-match negate-condition="yes" collation="i;ascii-casemap">EXAMPLE</text-match></prop-filter></filter>`, false},
		{`<filter><prop-filter name="TEL"/><prop-filter name="EMAIL"><param-filter name="PREF"><is-not-defined/></param-filter></prop-filter></filter>`, true},
	} {
		q, err := parse(tc.filter)
		require.NoError(t, err)
		assert.Equal(t, 2, q.limit)
		ok, err := q.filter.matches(body)
		require.NoError(t, err)
		assert.Equal(t, tc.want, ok, tc.filter)
	}
	for _, bad := range []string{`<filter test="bad"/>`, `<filter><prop-filter name="FN"><text-match collation="bogus"/></prop-filter></filter>`, `<filter xmlns="DAV:"/>`, `<filter><unknown/></filter>`, `<!DOCTYPE filter><filter/>`, `<filter/>` + strings.Repeat("<x>", 70)} {
		_, err := parse(bad)
		require.Error(t, err)
	}
	for _, href := range []string{"https://other.example" + peoplePath + "one.vcf", "//other.example" + peoplePath + "one.vcf", peoplePath + "sub/one.vcf", peoplePath + "one.vcf?key=1", "/elsewhere/one.vcf"} {
		data, err := AddressbookMultigetBody([]PropertyName{GetETagProperty}, []string{href})
		require.NoError(t, err)
		_, err = parseDAVRequest(bytes.NewReader(data), true, &url.URL{Scheme: "https", Host: "reader.example"})
		require.Error(t, err, href)
	}
}

func TestCardDAVServeTagsSurviveReopen(t *testing.T) {
	ctx := t.Context()
	path := t.TempDir() + "/contacts.db"
	open := func() *store.Store {
		st, err := store.Open(path)
		require.NoError(t, err)
		t.Cleanup(func() { _ = st.Close() })
		require.NoError(t, st.InitSchemaContext(ctx))
		return st
	}
	st := open()
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Saved Example"})
	require.NoError(t, err)
	preview, err := ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	tag, err := bookTag(ctx, st)
	require.NoError(t, err)
	require.NoError(t, st.Close())
	reopened := open()
	after, err := bookTag(ctx, reopened)
	require.NoError(t, err)
	assert.Equal(t, tag, after)
	current, err := ReviewExport(ctx, reopened, p.ID, false, "")
	require.NoError(t, err)
	assert.Equal(t, preview.VCard, current.VCard)
}
