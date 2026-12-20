package carddav

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"log/slog"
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

func bookTag(ctx context.Context, st *store.Store) (string, error) {
	return (&davStream{}).members(ctx, st, true, false)
}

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
	pending, err := st.PendingCardDAVExportReviews(ctx)
	require.NoError(t, err)
	assert.Equal(t, []int64{id}, pending)
	_, err = ReviewExport(ctx, st, id, true, local.ApprovalToken)
	require.ErrorIs(t, err, store.ErrCardDAVReviewStale)
	current, err := ReviewExport(ctx, st, id, false, "")
	require.NoError(t, err)
	_, err = ReviewExport(ctx, st, id, true, current.ApprovalToken)
	require.NoError(t, err)
	pending, err = st.PendingCardDAVExportReviews(ctx)
	require.NoError(t, err)
	assert.Empty(t, pending)
}

type cancelOnCardWrite struct {
	*httptest.ResponseRecorder

	cancel context.CancelFunc
}

func (w cancelOnCardWrite) Write(p []byte) (int, error) {
	w.cancel()
	n, err := w.ResponseRecorder.Write(p)
	if err != nil {
		return n, fmt.Errorf("record DAV response: %w", err)
	}
	return n, nil
}

func serveRequest(t *testing.T, st *store.Store, method, path, depth, etag string, body []byte, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, "https://reader.example"+path, bytes.NewReader(body))
	if depth != "" {
		r.Header.Set("Depth", depth)
	}
	if etag != "" {
		r.Header.Set("If-None-Match", etag)
	}
	w := httptest.NewRecorder()
	ServeDAV(w, r, st, &url.URL{Scheme: "https", Host: r.Host}, "reader")
	require.Equal(t, status, w.Code, w.Body.String())
	return w
}

func TestCardDAVServeReadBook(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Renée\vExample"})
	require.NoError(t, err)
	_, err = st.RetirePersonUIDAliasContext(ctx, "old +%?#", &person.ID, "merge")
	require.NoError(t, err)
	preview, err := ReviewExport(ctx, st, person.ID, false, "")
	require.NoError(t, err)
	require.Contains(t, preview.VCard, "VERSION:3.0\r\n")
	require.Contains(t, preview.VCard, "\r\nN:;;;;\r\n")
	require.Contains(t, preview.VCard, "Renée\uFFFDExample")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ServeDAV(w, r, st, &url.URL{Scheme: "http", Host: r.Host}, "reader")
	}))
	t.Cleanup(server.Close)
	discovery, err := Discover(ctx, newFixtureClient(t, server.URL, "test", "reader"), server.URL+davRoot)
	require.NoError(t, err)
	require.Len(t, discovery.Books, 1)
	assert.Equal(t, peoplePath, discovery.Books[0].URL.Path)
	request := func(method, path, depth, etag string, body []byte, status int) *httptest.ResponseRecorder {
		t.Helper()
		return serveRequest(t, st, method, path, depth, etag, body, status)
	}
	path := cardPath(person.VCardUID)
	alias := cardPath("old +%?#")
	request("GET", path, "", "", nil, 404)
	_, err = ReviewExport(ctx, st, person.ID, true, preview.ApprovalToken)
	require.NoError(t, err)
	get := request("GET", path, "", "", nil, 200)
	assert.Equal(t, preview.VCard, get.Body.String())
	read, cancel := context.WithCancel(ctx)
	defer cancel()
	w := cancelOnCardWrite{httptest.NewRecorder(), cancel}
	ServeDAV(w, httptest.NewRequestWithContext(read, "GET", path, nil), st, &url.URL{}, "reader")
	require.ErrorIs(t, read.Err(), context.Canceled)
	assert.Equal(t, 200, w.Code)
	assert.Equal(t, preview.VCard, w.Body.String())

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
	multi, err := AddressbookMultigetBody(props, []string{"https://reader.example" + path, alias, path, alias, peoplePath + "missing.vcf"})
	require.NoError(t, err)
	rows := parse(request("REPORT", peoplePath, "1", "", multi, 207))
	require.Len(t, rows, 3)
	assert.Equal(t, path, rows[0].Href)
	assert.Equal(t, alias, rows[1].Href)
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
	names := request("PROPFIND", path, "0", "", []byte(`<propfind xmlns="DAV:"><propname/></propfind>`), 207)
	type propResponse struct {
		Stats []struct {
			Status string `xml:"status"`
			Prop   struct {
				ContentType *string `xml:"DAV: getcontenttype"`
				Tag         string  `xml:"http://calendarserver.org/ns/ getctag"`
			} `xml:"prop"`
		} `xml:"response>propstat"`
	}
	var nameResponse propResponse
	require.NoError(t, xml.Unmarshal(names.Body.Bytes(), &nameResponse))
	require.Len(t, nameResponse.Stats, 1)
	assert.Equal(t, "HTTP/1.1 200 OK", nameResponse.Stats[0].Status)
	require.NotNil(t, nameResponse.Stats[0].Prop.ContentType)
	assert.Empty(t, *nameResponse.Stats[0].Prop.ContentType)
	mixed := request("PROPFIND", path, "0", "", []byte(`<propfind xmlns="DAV:"><prop><getetag/><getetag xmlns=""/></prop></propfind>`), 207)
	var decoded struct {
		Stats []struct {
			Status string `xml:"status"`
			ETag   struct {
				XMLName xml.Name `xml:"getetag"`
			} `xml:"prop>getetag"`
		} `xml:"response>propstat"`
	}
	require.NoError(t, xml.Unmarshal(mixed.Body.Bytes(), &decoded))
	require.Len(t, decoded.Stats, 2)
	assert.Equal(t, "HTTP/1.1 200 OK", decoded.Stats[0].Status)
	assert.Equal(t, xml.Name{Space: davNamespace, Local: "getetag"}, decoded.Stats[0].ETag.XMLName)
	assert.Equal(t, "HTTP/1.1 404 Not Found", decoded.Stats[1].Status)
	assert.Equal(t, xml.Name{Local: "getetag"}, decoded.Stats[1].ETag.XMLName)
	find, err := PropfindBody([]PropertyName{ResourceTypeProperty, dav("unknown")})
	require.NoError(t, err)
	rows = parse(request("PROPFIND", peoplePath, "0", "", find, 207))
	require.Len(t, rows, 1)
	require.Len(t, rows[0].PropStats, 2)
	assert.Equal(t, 404, rows[0].PropStats[1].StatusCode)
	require.Len(t, parse(request("PROPFIND", peoplePath, "1", "", find, 207)), 2)
	request("PROPFIND", peoplePath, "infinity", "", find, 403)
	collectionTag := func() string {
		t.Helper()
		w := request("PROPFIND", peoplePath, "0", "", []byte(`<propfind xmlns="DAV:"><prop><getctag xmlns="http://calendarserver.org/ns/"/></prop></propfind>`), 207)
		var collection propResponse
		require.NoError(t, xml.Unmarshal(w.Body.Bytes(), &collection))
		require.Len(t, collection.Stats, 1)
		assert.Equal(t, "HTTP/1.1 200 OK", collection.Stats[0].Status)
		require.NotEmpty(t, collection.Stats[0].Prop.Tag)
		return collection.Stats[0].Prop.Tag
	}
	first := collectionTag()
	included := request("PROPFIND", peoplePath, "0", "", []byte(`<propfind xmlns="DAV:"><allprop/><include>
		<getctag xmlns="http://calendarserver.org/ns/"/><displayname/><unknown/><unknown/>
	</include></propfind>`), 207)
	var all propResponse
	require.NoError(t, xml.Unmarshal(included.Body.Bytes(), &all))
	require.Len(t, all.Stats, 2)
	assert.Equal(t, first, all.Stats[0].Prop.Tag)
	assert.Equal(t, "HTTP/1.1 404 Not Found", all.Stats[1].Status)
	for _, name := range []string{"getctag", "displayname", "resourcetype", "unknown"} {
		assert.Equal(t, 1, strings.Count(included.Body.String(), "<"+name))
	}
	for _, selector := range []string{"<prop/>", "<propname/>", ""} {
		request("PROPFIND", peoplePath, "0", "", []byte(`<propfind xmlns="DAV:">`+selector+`<include><displayname/></include></propfind>`), 400)
	}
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
	var missing []string
	for _, row := range parse(request("REPORT", peoplePath, "1", "", multi, 207)) {
		missing = append(missing, row.Href)
		assert.Equal(t, 404, row.StatusCode)
	}
	assert.ElementsMatch(t, []string{path, alias, peoplePath + "missing.vcf"}, missing)
}

func TestCardDAVServeQueryFilters(t *testing.T) {
	body := []byte("BEGIN:VCARD\r\nVERSION:3.0\r\nFN:Renée Example\r\nEMAIL;TYPE=WORK:reader@example.test\r\nEND:VCARD\r\n")
	query := func(filter string) string {
		return `<addressbook-query xmlns="urn:ietf:params:xml:ns:carddav"><prop xmlns="DAV:"><getetag/></prop>` + filter + `<limit><nresults>2</nresults></limit></addressbook-query>`
	}
	parse := func(filter string) (davRequest, error) {
		return parseDAVRequest(strings.NewReader(query(filter)), true, &url.URL{})
	}
	for _, tc := range []struct {
		filter string
		want   bool
	}{
		{`<filter test="allof"><prop-filter name="fn"><text-match match-type="starts-with">RENÉE</text-match></prop-filter><prop-filter name="tel"><is-not-defined/></prop-filter></filter>`, true},
		{`<filter test="allof"><prop-filter name="fn"><text-match match-type="starts-with">née</text-match></prop-filter><prop-filter name="tel"><is-not-defined/></prop-filter></filter>`, false},
		{`<filter><prop-filter name="email" test="allof"><param-filter name="type"><text-match match-type="equals">work</text-match></param-filter><text-match match-type="ends-with">.test</text-match></prop-filter></filter>`, true},
		{`<filter><prop-filter name="email" test="allof"><param-filter name="type"><text-match match-type="equals">work</text-match></param-filter><text-match match-type="ends-with">example</text-match></prop-filter></filter>`, false},
		{`<filter><prop-filter name="FN"><text-match collation="i;octet">renée</text-match></prop-filter></filter>`, false},
		{`<filter><prop-filter name="EMAIL"><text-match negate-condition="yes" collation="i;ascii-casemap">EXAMPLE</text-match></prop-filter></filter>`, false},
		{`<filter><prop-filter name="TEL"/><prop-filter name="EMAIL"><param-filter name="PREF"><is-not-defined/></param-filter></prop-filter></filter>`, true},
	} {
		q, err := parse(tc.filter)
		require.NoError(t, err)
		assert.Equal(t, 2, q.limit)
		env, err := vcard.ParseResourceEnvelope(body)
		require.NoError(t, err)
		assert.Equal(t, tc.want, q.filter.matches(env), tc.filter)
	}
	for _, bad := range []string{`<filter test="bad"/>`, `<filter><prop-filter name="FN"><text-match collation="bogus"/></prop-filter></filter>`, `<filter xmlns="DAV:"/>`, `<filter><unknown/></filter>`} {
		_, err := parse(bad)
		require.Error(t, err)
	}
	_, err := parseDAVRequest(strings.NewReader(`<!DOCTYPE addressbook-query>`+query("<filter/>")), true, &url.URL{})
	require.ErrorIs(t, err, errDAVRequest)
	depth := DefaultXMLLimits().MaxDepth
	_, err = parse(strings.Repeat("<filter>", depth) + strings.Repeat("</filter>", depth))
	require.ErrorIs(t, err, ErrXMLLimit)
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
	st := testutil.NewSQLiteTestStoreAt(t, path)
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Saved Example"})
	require.NoError(t, err)
	preview, err := ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	tag, err := bookTag(ctx, st)
	require.NoError(t, err)
	token := syncBook(t, st, "").SyncToken
	require.NoError(t, st.Close())
	reopened, err := store.Open(path)
	require.NoError(t, err)
	t.Cleanup(func() { _ = reopened.Close() })
	assert.Empty(t, syncBook(t, reopened, token).Responses)
	after, err := bookTag(ctx, reopened)
	require.NoError(t, err)
	assert.Equal(t, tag, after)
	current, err := ReviewExport(ctx, reopened, p.ID, false, "")
	require.NoError(t, err)
	assert.Equal(t, preview.VCard, current.VCard)
}

func TestCardDAVServeCollectionTagOrder(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	// Both insertion order and length-prefixed href order differ from UID order.
	for _, uid := range []string{"a", "Z-long"} {
		var id int64
		require.NoError(t, st.DB().QueryRowContext(ctx, st.Rebind(`INSERT INTO persons (vcard_uid,display_name) VALUES (?,?) RETURNING id`), uid, "Example").Scan(&id))
		_, err := ReviewExport(ctx, st, id, true, "")
		require.NoError(t, err)
	}
	var pairs strings.Builder
	for _, uid := range []string{"Z-long", "a"} {
		href := cardPath(uid)
		tag := serveRequest(t, st, "GET", href, "", "", nil, 200).Header().Get("ETag")
		fmt.Fprintf(&pairs, "%d:%s%d:%s", len(href), href, len(tag), tag)
	}
	got, err := bookTag(ctx, st)
	require.NoError(t, err)
	assert.Equal(t, vcard.ContentHash([]byte(pairs.String())), got)
}

func captureServeSQL(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	store.ConfigureSQLLogging(store.SQLLogOptions{FullTrace: true})
	t.Cleanup(func() { store.ConfigureSQLLogging(store.SQLLogOptions{}) })
	return &logs
}

func TestCardDAVServeCollectionDepth(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	hidden, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Hidden Example"})
	require.NoError(t, err)
	var people []*store.Person
	for _, name := range []string{"First Example", "Second Example"} {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
		people = append(people, p)
	}
	logs := captureServeSQL(t)
	_, err = st.CreateAttributeDefinitionContext(ctx, store.AttributeDefinitionInput{
		ObjectType: store.AttributeObjectPerson, Slug: "sync_probe", UniversalID: "test-sync-probe", VCardProperty: new("X-SYNC-PROBE"),
		Label: "Probe", ValueType: store.AttributeValueText, FieldType: store.AttributeFieldText,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, strings.Count(logs.String(), "carddav_book_changes"), logs.String())
	logs.Reset()
	var paths []string
	for _, p := range people {
		paths = append(paths, cardPath(p.VCardUID))
		_, err = ReviewExport(ctx, st, p.ID, true, "")
		require.NoError(t, err)
	}
	// Approval and journaling share one profile load per card.
	assert.Equal(t, len(people), strings.Count(logs.String(), "FROM person_media"), logs.String())
	logs.Reset()
	syncPage := syncBook(t, st, "")
	require.Len(t, syncPage.Responses, len(people))
	assert.Equal(t, 1, strings.Count(logs.String(), `"stmt":`), logs.String())
	for _, row := range syncPage.Responses {
		require.Len(t, row.PropStats, 1)
		get := serveRequest(t, st, "GET", row.Href, "", "", nil, 200)
		assert.Equal(t, get.Header().Get("ETag"), row.PropStats[0].Properties.GetETag)
	}

	_, err = st.RetirePersonUIDAliasContext(ctx, "retired", &people[0].ID, "merge")
	require.NoError(t, err)
	list := func(method, depth string, body []byte) []string {
		t.Helper()
		w := serveRequest(t, st, method, peoplePath, depth, "", body, 207)
		ms, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
		require.NoError(t, err)
		var hrefs []string
		for _, row := range ms.Responses {
			hrefs = append(hrefs, row.Href)
		}
		return hrefs
	}
	props := []PropertyName{GetETagProperty}
	query, err := AddressbookQueryBody(props)
	require.NoError(t, err)
	assert.Empty(t, list("REPORT", "0", query))
	assert.Empty(t, list("REPORT", "", query))
	assert.ElementsMatch(t, paths, list("REPORT", "1", query))
	multi, err := AddressbookMultigetBody(props, paths[:1])
	require.NoError(t, err)

	for _, body := range []string{"<propname/>", "<prop><resourcetype/></prop>"} {
		logs.Reset()
		find := []byte(`<propfind xmlns="DAV:">` + body + `</propfind>`)
		assert.ElementsMatch(t, []string{peoplePath, paths[0], paths[1]}, list("PROPFIND", "1", find))
		assert.Contains(t, logs.String(), "carddav_exports")
		assert.Equal(t, 1, strings.Count(logs.String(), `"stmt":`), logs.String())
	}
	logs.Reset()
	names := []byte(`<addressbook-query xmlns="urn:ietf:params:xml:ns:carddav"><propname xmlns="DAV:"/><filter/></addressbook-query>`)
	assert.ElementsMatch(t, paths, list("REPORT", "1", names))
	assert.Contains(t, logs.String(), "carddav_exports")
	assert.Equal(t, 1, strings.Count(logs.String(), `"stmt":`), logs.String())

	// Membership probes use untraced QueryRowContext. Profile loads also
	// perform traced multi-row reads, as the ETag request below demonstrates.
	logs.Reset()
	hrefs := []string{paths[0], cardPath("retired"), cardPath(hidden.VCardUID), cardPath("missing")}
	body := `<addressbook-multiget xmlns="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:"><D:href>` +
		strings.Join(hrefs, "</D:href><D:href>") + `</D:href></addressbook-multiget>`
	w := serveRequest(t, st, "REPORT", peoplePath, "0", "", []byte(body), 207)
	ms, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
	require.NoError(t, err)
	require.Len(t, ms.Responses, len(hrefs))
	for i, code := range []int{200, 200, 404, 404} {
		assert.Equal(t, MultiStatusResponse{Href: hrefs[i], StatusCode: code}, ms.Responses[i])
	}
	for i, code := range []int{207, 207, 404, 404} {
		serveRequest(t, st, "PROPFIND", hrefs[i], "0", "", []byte(`<propfind xmlns="DAV:"><propname/></propfind>`), code)
	}
	assert.NotContains(t, logs.String(), `"stmt":`)

	logs.Reset()
	assert.Equal(t, paths[:1], list("REPORT", "0", multi))
	reads := strings.Count(logs.String(), `"stmt":`)
	require.Positive(t, reads)
	logs.Reset()
	encoded := fmt.Sprintf("%s%%%02X%s", peoplePath, paths[0][len(peoplePath)], paths[0][len(peoplePath)+1:])
	repeated, err := AddressbookMultigetBody(props, []string{paths[0], encoded, paths[0]})
	require.NoError(t, err)
	assert.Equal(t, paths[:1], list("REPORT", "0", repeated))
	assert.Equal(t, reads, strings.Count(logs.String(), `"stmt":`), logs.String())
}

func TestCardDAVServeSelectedFields(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	var paths []string
	for _, name := range []string{"First Example", "Second Example"} {
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
		paths = append(paths, cardPath(p.VCardUID))
		_, err = st.AddPersonContactPointContext(ctx, p.ID, store.PersonContactPointInput{
			AddressKind: store.ContactAddressEmail, OriginalValue: strings.ToLower(strings.Fields(name)[0]) + "@example.test",
			Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
		})
		require.NoError(t, err)
		_, err = st.AppendPersonNoteContext(ctx, store.PersonNoteAppendInput{PersonID: p.ID, Text: "Private detail", Source: store.ProvenanceUser})
		require.NoError(t, err)
		_, err = ReviewExport(ctx, st, p.ID, true, "")
		require.NoError(t, err)
	}
	listing := serveRequest(t, st, "PROPFIND", peoplePath, "1", "", nil, 207)
	ms, err := ParseMultiStatus(listing.Body.Bytes(), DefaultXMLLimits())
	require.NoError(t, err)
	require.Len(t, ms.Responses, 3)
	assert.ElementsMatch(t, paths, []string{ms.Responses[0].Href, ms.Responses[1].Href})
	assert.Equal(t, peoplePath, ms.Responses[2].Href)
	tag, err := bookTag(ctx, st)
	require.NoError(t, err)
	assert.Contains(t, listing.Body.String(), tag)
	get := serveRequest(t, st, "GET", paths[0], "", "", nil, 200)
	reportRequest := func(body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return serveRequest(t, st, "REPORT", peoplePath, "1", "", []byte(body), status)
	}
	require.Contains(t, get.Body.String(), "Private detail")
	const queryStart = `<addressbook-query xmlns="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:">`
	const queryEnd = `<filter><prop-filter name="FN"><text-match>First</text-match></prop-filter></filter></addressbook-query>`
	const multiStart = `<addressbook-multiget xmlns="urn:ietf:params:xml:ns:carddav" xmlns:D="DAV:">`
	multiEnd := `<D:href>` + paths[0] + `</D:href></addressbook-multiget>`
	for _, body := range []string{queryStart + queryEnd, multiStart + multiEnd} {
		w := reportRequest(body, 207)
		result, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
		require.NoError(t, err)
		require.Len(t, result.Responses, 1)
		assert.Equal(t, MultiStatusResponse{Href: paths[0], StatusCode: 200}, result.Responses[0])
	}
	limited := reportRequest(queryStart+`<filter/><limit><nresults>1</nresults></limit></addressbook-query>`, 207)
	result, err := ParseMultiStatus(limited.Body.Bytes(), DefaultXMLLimits())
	require.NoError(t, err)
	require.Len(t, result.Responses, 2)
	assert.Equal(t, 200, result.Responses[0].StatusCode)
	assert.Equal(t, 507, result.Responses[1].StatusCode)

	const full = `<address-data/>`
	const partial = `<address-data><prop name="fn" novalue="yes"/><prop name="EMAIL" novalue="no"/></address-data>`
	for _, duplicate := range []string{full + partial, partial + full} {
		reportRequest(queryStart+"<D:prop>"+duplicate+"</D:prop>"+queryEnd, 400)
	}
	const fields = `<D:prop><D:getetag/>` + partial + `</D:prop>`
	for _, report := range []string{queryStart + fields + queryEnd, multiStart + fields + multiEnd} {
		w := reportRequest(report, 207)
		result, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
		require.NoError(t, err)
		require.Len(t, result.Responses, 1)
		row := result.Responses[0]
		assert.Equal(t, paths[0], row.Href)
		require.Len(t, row.PropStats, 1)
		props := row.PropStats[0].Properties
		assert.Equal(t, get.Header().Get("ETag"), props.GetETag)
		assert.Contains(t, props.AddressData, "FN:\r\n")
		assert.Contains(t, props.AddressData, "first@example.test")
		assert.NotContains(t, props.AddressData, "First Example")
		assert.NotContains(t, props.AddressData, "NOTE")
		reportRequest(strings.Replace(report, `novalue="yes"`, `novalue="bad"`, 1), 400)
	}
}

func TestEmptyDAVRequest(t *testing.T) {
	for _, body := range []string{"", " \r\n"} {
		q, err := parseDAVRequest(strings.NewReader(body), false, &url.URL{})
		require.NoError(t, err)
		assert.Nil(t, q.props)
		_, err = parseDAVRequest(strings.NewReader(body), true, &url.URL{})
		require.ErrorIs(t, err, errDAVRequest)
	}
}
