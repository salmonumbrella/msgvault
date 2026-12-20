package carddav

import (
	"bytes"
	"fmt"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func syncBook(t *testing.T, st *store.Store, token string) MultiStatus {
	t.Helper()
	body, err := SyncCollectionBody(token)
	require.NoError(t, err)
	w := serveRequest(t, st, "REPORT", peoplePath, "", "", body, 207)
	ms, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
	require.NoError(t, err)
	require.NotEmpty(t, ms.SyncToken)
	return ms
}

func TestCardDAVServeInferredProfile(t *testing.T) {
	inferred := store.ValueEnvelopeInput{Source: store.ProvenanceExtraction}
	for _, tc := range []struct {
		property string
		patch    store.PersonProfilePatch
	}{
		{"CATEGORIES", store.PersonProfilePatch{Categories: &store.PersonCategoryPatch{Add: []store.PersonCategoryInput{{
			OriginalValue: "Private category", Envelope: inferred,
		}}}}},
		{"BDAY", store.PersonProfilePatch{Dates: &store.PersonDatePatch{Add: []store.PersonDateInput{{
			DateKind: store.PersonDateBirthday, Date: store.PartialDate{Year: new(2001), Month: new(2), Day: new(3)}, Envelope: inferred,
		}}}}},
		{"PHOTO", store.PersonProfilePatch{Media: &store.PersonMediaPatch{Add: []store.PersonMediaInput{{
			MediaKind: store.PersonMediaPhoto, URI: new("https://example.org/private.jpg"), Envelope: inferred,
		}}}}},
	} {
		t.Run(tc.property, func(t *testing.T) {
			ctx := t.Context()
			st := testutil.NewTestStore(t)
			p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Example"})
			require.NoError(t, err)
			hidden, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Hidden"})
			require.NoError(t, err)
			old, err := ReviewExport(ctx, st, p.ID, true, "")
			require.NoError(t, err)
			token := syncBook(t, st, "").SyncToken
			for _, person := range []*store.Person{p, hidden} {
				_, err = st.ApplyPersonProfilePatchContext(ctx, person.ID, person.Revision, tc.patch)
				require.NoError(t, err)
			}
			path := cardPath(p.VCardUID)
			hold := syncBook(t, st, token)
			assert.Equal(t, []MultiStatusResponse{{Href: path, StatusCode: 404}}, hold.Responses)
			assert.Equal(t, hold, syncBook(t, st, token))
			assert.Empty(t, syncBook(t, st, "").Responses)
			serveRequest(t, st, "GET", path, "", "", nil, 404)
			for _, stale := range []string{"", old.ApprovalToken} {
				_, err = ReviewExport(ctx, st, p.ID, true, stale)
				require.ErrorIs(t, err, store.ErrCardDAVReviewStale)
			}
			preview, err := ReviewExport(ctx, st, p.ID, false, "")
			require.NoError(t, err)
			require.Contains(t, preview.VCard, tc.property)
			_, err = ReviewExport(ctx, st, p.ID, true, preview.ApprovalToken)
			require.NoError(t, err)
			live := syncBook(t, st, hold.SyncToken)
			require.Len(t, live.Responses, 1)
			assert.Equal(t, path, live.Responses[0].Href)
			assert.Equal(t, preview.VCard, serveRequest(t, st, "GET", path, "", "", nil, 200).Body.String())
		})
	}
}

type pausedCardWriter struct {
	*httptest.ResponseRecorder

	started, resume chan struct{}
}

func (w pausedCardWriter) Write(data []byte) (int, error) {
	select {
	case w.started <- struct{}{}:
		<-w.resume
	case <-w.resume:
	}
	n, err := w.ResponseRecorder.Write(data)
	if err != nil {
		return n, fmt.Errorf("record conditional GET: %w", err)
	}
	return n, nil
}

func TestCardDAVServeConditionalGETReleasesSnapshot(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Example"})
	require.NoError(t, err)
	_, err = ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	path := cardPath(p.VCardUID)
	get := serveRequest(t, st, "GET", path, "", "", nil, 200)
	r := httptest.NewRequestWithContext(ctx, "GET", "https://reader.example"+path, nil)
	r.Header.Set("If", "(["+get.Header().Get("ETag")+"])")
	w := pausedCardWriter{httptest.NewRecorder(), make(chan struct{}), make(chan struct{})}
	done := make(chan struct{})
	before := st.DB().Stats().InUse
	go func() {
		defer close(done)
		ServeDAV(w, r, st, &url.URL{Scheme: "https", Host: r.Host}, "reader")
	}()
	select {
	case <-done:
		require.Fail(t, "conditional GET returned without writing")
	case <-w.started:
		assert.Equal(t, before, st.DB().Stats().InUse)
		close(w.resume)
		<-done
	}
	assert.Equal(t, get.Body.String(), w.Body.String())
}

func TestCardDAVServeSyncCollection(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	empty := syncBook(t, st, "")
	assert.Empty(t, empty.Responses)
	hidden, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Private Example"})
	require.NoError(t, err)
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Public Example"})
	require.NoError(t, err)
	assert.Equal(t, empty, syncBook(t, st, empty.SyncToken))
	_, err = ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	href := cardPath(p.VCardUID)
	getTag := func() string { return serveRequest(t, st, "GET", href, "", "", nil, 200).Header().Get("ETag") }
	initial := syncBook(t, st, "")
	assert.Equal(t, initial, syncBook(t, st, empty.SyncToken))
	require.Len(t, initial.Responses, 1)
	assert.Equal(t, href, initial.Responses[0].Href)
	require.Len(t, initial.Responses[0].PropStats, 1)
	tag := getTag()
	assert.Equal(t, tag, initial.Responses[0].PropStats[0].Properties.GetETag)
	assert.Empty(t, syncBook(t, st, initial.SyncToken).Responses)
	collection, err := url.Parse("http://127.0.0.1" + peoplePath)
	require.NoError(t, err)
	remote := davRemote{client: newFixtureClient(t, collection.String(), "reader", "test")}
	changed, removed, next, more, err := remote.parseSyncPage(ctx, collection, initial)
	require.NoError(t, err)
	assert.Len(t, changed, 1)
	assert.Empty(t, removed)
	assert.False(t, more)
	assert.Equal(t, initial.SyncToken, next)
	p, err = st.UpdatePersonDisplayNameContext(ctx, p.ID, p.Revision, new("Edited Example"))
	require.NoError(t, err)
	edit := syncBook(t, st, next)
	require.Len(t, edit.Responses, 1)
	assert.Equal(t, getTag(), edit.Responses[0].PropStats[0].Properties.GetETag)
	assert.NotEqual(t, tag, getTag())
	p, err = st.UpdatePersonDisplayNameContext(ctx, p.ID, p.Revision, new("Public Example"))
	require.NoError(t, err)
	reverted := syncBook(t, st, next)
	assert.Equal(t, initial.Responses, reverted.Responses)
	assert.NotEqual(t, next, reverted.SyncToken)
	require.NoError(t, st.DisableCardDAVExport(ctx, p.ID))
	withdrawn := syncBook(t, st, reverted.SyncToken)
	assert.Equal(t, []MultiStatusResponse{{Href: href, StatusCode: 404}}, withdrawn.Responses)
	assert.Equal(t, withdrawn, syncBook(t, st, empty.SyncToken))
	_, err = ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	restored := syncBook(t, st, reverted.SyncToken)
	assert.Equal(t, initial.Responses, restored.Responses)
	assert.NotEqual(t, reverted.SyncToken, restored.SyncToken)
	appendInferenceReviewNote(t, st, p.ID, "Hold for approval")
	report := fmt.Sprintf(`<sync-collection xmlns="DAV:"><sync-token>%s</sync-token><sync-level>1</sync-level><prop><address-data xmlns="urn:ietf:params:xml:ns:carddav"/></prop></sync-collection>`, restored.SyncToken)
	w := serveRequest(t, st, "REPORT", peoplePath, "0", "", []byte(report), 207)
	for _, private := range []string{hidden.VCardUID, "Private Example", "Hold for approval", "Public Example", "address-data"} {
		assert.NotContains(t, w.Body.String(), private)
	}
	hold, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
	require.NoError(t, err)
	require.NotEmpty(t, hold.SyncToken)
	assert.Equal(t, []MultiStatusResponse{{Href: href, StatusCode: 404}}, hold.Responses)
	appendInferenceReviewNote(t, st, p.ID, "Still private")
	assert.Equal(t, hold.SyncToken, syncBook(t, st, hold.SyncToken).SyncToken)
	preview, err := ReviewExport(ctx, st, p.ID, false, "")
	require.NoError(t, err)
	_, err = ReviewExport(ctx, st, p.ID, true, preview.ApprovalToken)
	require.NoError(t, err)
	live := syncBook(t, st, hold.SyncToken)
	require.Len(t, live.Responses, 1)
	assert.Equal(t, getTag(), live.Responses[0].PropStats[0].Properties.GetETag)
	p, err = st.GetPersonContext(ctx, p.ID)
	require.NoError(t, err)
	require.NoError(t, st.DeletePersonContext(ctx, p.ID, p.Revision))
	deleted := syncBook(t, st, live.SyncToken)
	assert.Equal(t, withdrawn.Responses, deleted.Responses)
	changed, removed, _, more, err = remote.parseSyncPage(ctx, collection, deleted)
	require.NoError(t, err)
	assert.Empty(t, changed)
	assert.Len(t, removed, 1)
	assert.False(t, more)
	assert.Empty(t, syncBook(t, st, "").Responses)
}

func TestCardDAVServeSyncAttributeOrder(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Example"})
	require.NoError(t, err)
	set := func(slug, value string) {
		t.Helper()
		_, err := st.SetPersonAttributeValueContext(ctx, store.PersonAttributeValueInput{
			PersonID: p.ID, DefinitionSlug: slug, Source: store.ProvenanceUser,
			Value: store.AttributeValue{Type: store.AttributeValueText, Text: &value},
		})
		require.NoError(t, err)
	}
	var first *store.AttributeDefinition
	for i, slug := range []string{"alpha", "beta"} {
		def, err := st.CreateAttributeDefinitionContext(ctx, store.AttributeDefinitionInput{
			ObjectType: store.AttributeObjectPerson, UniversalID: "test-" + slug, Slug: slug, Label: slug,
			ValueType: store.AttributeValueText, FieldType: store.AttributeFieldText, APIMutable: true,
			VCardProperty: new("X-" + strings.ToUpper(slug)), DisplayOrder: int64(i),
		})
		require.NoError(t, err)
		if i == 0 {
			first = def
		}
		set(slug, slug)
	}
	_, err = ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	get := func() *httptest.ResponseRecorder {
		return serveRequest(t, st, "GET", cardPath(p.VCardUID), "", "", nil, 200)
	}
	before := get()
	require.Contains(t, before.Body.String(), "X-ALPHA:alpha")
	require.Contains(t, before.Body.String(), "X-BETA:beta")
	initial := syncBook(t, st, "")
	ctag, err := bookTag(ctx, st)
	require.NoError(t, err)

	_, err = st.UpdateAttributeDefinitionContext(ctx, first.ID, first.Revision, store.AttributeDefinitionUpdate{DisplayOrder: new(int64(2))})
	require.NoError(t, err)
	reordered := get()
	assert.Equal(t, before.Body.String(), reordered.Body.String())
	assert.Equal(t, before.Header().Get("ETag"), reordered.Header().Get("ETag"))
	after, err := bookTag(ctx, st)
	require.NoError(t, err)
	assert.Equal(t, ctag, after)
	full := syncBook(t, st, "")
	require.Len(t, full.Responses, 1)
	assert.Equal(t, reordered.Header().Get("ETag"), full.Responses[0].PropStats[0].Properties.GetETag)
	assert.Equal(t, initial, full)
	assert.Empty(t, syncBook(t, st, initial.SyncToken).Responses)

	set("alpha", "updated")
	edited := get()
	assert.Contains(t, edited.Body.String(), "X-ALPHA:updated")
	assert.NotEqual(t, before.Header().Get("ETag"), edited.Header().Get("ETag"))
	delta := syncBook(t, st, initial.SyncToken)
	require.Len(t, delta.Responses, 1)
	assert.NotEqual(t, initial.SyncToken, delta.SyncToken)
	assert.Equal(t, edited.Header().Get("ETag"), delta.Responses[0].PropStats[0].Properties.GetETag)
	assert.Equal(t, delta, syncBook(t, st, ""))
}

func TestCardDAVServeSyncPages(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	add := func(name string) *store.Person {
		t.Helper()
		p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
		_, err = ReviewExport(ctx, st, p.ID, true, "")
		require.NoError(t, err)
		return p
	}
	first := add("First Example")
	old := add("Removed Example")
	require.NoError(t, st.DisableCardDAVExport(ctx, old.ID))
	second := add("Second Example")
	third := add("Third Example")
	page := func(token string, person *store.Person, removed, more bool) string {
		t.Helper()
		body := fmt.Sprintf(`<sync-collection xmlns="DAV:"><sync-token>%s</sync-token><sync-level>infinite</sync-level>
 <limit xmlns:x="urn:example"><nresults>1</nresults><x:hint><nresults>9</nresults></x:hint></limit>
 <prop><getetag/><unknown xmlns="urn:example"/><address-data xmlns="urn:ietf:params:xml:ns:carddav">
 <prop name="FN" hint="ignore"/><hint xmlns="urn:example">ignore</hint></address-data></prop></sync-collection>`, token)
		w := serveRequest(t, st, "REPORT", peoplePath, "0", "", []byte(body), 207)
		raw := w.Body.String()
		assert.Equal(t, 1, strings.Count(raw, "<sync-token"))
		assert.True(t, strings.HasSuffix(raw, "</sync-token></multistatus>"))
		assert.NotContains(t, raw, old.VCardUID)
		ms, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
		require.NoError(t, err)
		if more {
			require.Len(t, ms.Responses, 2)
			assert.Equal(t, 507, ms.Responses[1].StatusCode)
			assert.Equal(t, peoplePath, ms.Responses[1].Href)
			assert.Contains(t, raw, `<error xmlns="DAV:"><number-of-matches-within-limits xmlns="DAV:">`)
		} else {
			require.Len(t, ms.Responses, 1)
		}
		row := ms.Responses[0]
		assert.Equal(t, cardPath(person.VCardUID), row.Href)
		if removed {
			assert.Equal(t, 404, row.StatusCode)
			assert.Empty(t, row.PropStats)
		} else {
			require.Len(t, row.PropStats, 2)
			assert.Equal(t, 404, row.PropStats[1].StatusCode)
			assert.Contains(t, raw, `<unknown xmlns="urn:example"`)
			data := row.PropStats[0].Properties.AddressData
			assert.Contains(t, data, "FN:"+*person.DisplayName)
			assert.NotContains(t, data, "UID:")
		}
		require.NotEmpty(t, ms.SyncToken)
		return ms.SyncToken
	}
	one := page("", first, false, true)
	assert.Equal(t, one, page("", first, false, true))
	two := page(one, second, false, true)
	require.NoError(t, st.DisableCardDAVExport(ctx, first.ID))
	require.NoError(t, st.DisableCardDAVExport(ctx, second.ID))
	third, err := st.UpdatePersonDisplayNameContext(ctx, third.ID, third.Revision, new("Renamed Example"))
	require.NoError(t, err)
	three := page(two, first, true, true)
	four := page(three, second, true, true)
	done := page(four, third, false, false)
	assert.Equal(t, syncBook(t, st, "").SyncToken, done)
	assert.Empty(t, syncBook(t, st, done).Responses)
}

func TestCardDAVServeSyncExtensions(t *testing.T) {
	st := testutil.NewTestStore(t)
	p, err := st.CreateStandalonePersonContext(t.Context(), store.PersonCreateInput{Name: "Example"})
	require.NoError(t, err)
	_, err = ReviewExport(t.Context(), st, p.ID, true, "")
	require.NoError(t, err)
	extended := `<sync-collection xmlns="DAV:" xmlns:x="urn:example" x:mode="fast" hint="ignore">
 <prop><getetag x:hint="current"/></prop><sync-level>1<x:hint>ignore</x:hint></sync-level>
 <displayname/><filter><sync-token>ignored</sync-token></filter>
 <limit><nresults>2</nresults><sync-level>3</sync-level></limit>
 <filter xmlns="urn:ietf:params:xml:ns:carddav">ignored</filter>
 <x:extra><nested>ignore me</nested></x:extra><sync-token x:hint="empty"/></sync-collection>`
	w := serveRequest(t, st, "REPORT", peoplePath, "0", "", []byte(extended), 207)
	ms, err := ParseMultiStatus(w.Body.Bytes(), DefaultXMLLimits())
	require.NoError(t, err)
	assert.Equal(t, syncBook(t, st, ""), ms)
	depth := DefaultXMLLimits().MaxDepth
	deep := strings.Replace(extended, "ignore me", strings.Repeat("<x:n>", depth)+strings.Repeat("</x:n>", depth), 1)
	serveRequest(t, st, "REPORT", peoplePath, "0", "", []byte(deep), 413)
	badVersion := strings.Replace(extended, "<getetag x:hint=\"current\"/>",
		`<address-data xmlns="urn:ietf:params:xml:ns:carddav" version="4.0"/>`, 1)
	serveRequest(t, st, "REPORT", peoplePath, "0", "", []byte(badVersion), 400)
	for _, bad := range []string{"", "<sync-token/><sync-level>1</sync-level>", "<sync-level>1</sync-level><sync-level>1</sync-level><sync-token/><prop/>", "<sync-token/><sync-level>infinity</sync-level><prop/>", "<sync-token/><sync-level>1</sync-level><limit><nresults>0</nresults></limit><prop/>", "<sync-token/><sync-level>1</sync-level><prop/><prop/>", "<sync-token/><sync-token/><sync-level>1</sync-level><prop/>"} {
		serveRequest(t, st, "REPORT", peoplePath, "", "", []byte(`<sync-collection xmlns="DAV:">`+bad+`</sync-collection>`), 400)
	}
}

func TestCardDAVServeSyncProtocol(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	old := syncBook(t, st, "").SyncToken
	p, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Example"})
	require.NoError(t, err)
	_, err = ReviewExport(ctx, st, p.ID, true, "")
	require.NoError(t, err)
	token := syncBook(t, st, "").SyncToken
	prop := func(path, selector string) string {
		return serveRequest(t, st, "PROPFIND", path, "0", "", []byte(`<propfind xmlns="DAV:">`+selector+`</propfind>`), 207).Body.String()
	}
	assert.Contains(t, prop(peoplePath, "<propname/>"), "<sync-token")
	assert.NotContains(t, prop(peoplePath, "<allprop/>"), "<sync-token")
	assert.NotContains(t, prop(homePath, "<propname/>"), "<sync-token")
	explicit := prop(peoplePath, "<prop><supported-report-set/><sync-token/></prop>")
	assert.Contains(t, explicit, token)
	assert.Contains(t, explicit, `<sync-collection xmlns="DAV:">`)
	body, err := SyncCollectionBody(old)
	require.NoError(t, err)
	serveRequest(t, st, "REPORT", peoplePath, "1", "", body, 400)
	serveRequest(t, st, "REPORT", peoplePath, "infinity", "", body, 400)
	check := func(method, target, depth string, data []byte, want int, conditions ...string) {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, "https://reader.example"+target, bytes.NewReader(data))
		if depth != "" {
			r.Header.Set("Depth", depth)
		}
		for _, condition := range conditions {
			r.Header.Add("If", condition)
		}
		w := httptest.NewRecorder()
		ServeDAV(w, r, st, &url.URL{Scheme: "https", Host: r.Host}, "reader")
		assert.Equal(t, want, w.Code, "%s %s If %q", method, target, conditions)
	}
	for _, condition := range []struct {
		header string
		status int
	}{
		{"", 412}, {"(Not <not a URI>)", 412}, {"(Not <urn:token with spaces>)", 412}, {"(Not <urn:bad%zz>)", 412},
		{`(Not [ "tag"])`, 412}, {`(Not ["tag" ])`, 412},
		{`(Not ["])`, 412}, {`(Not ["bad tag"])`, 412}, {`(Not [W/"ok]tag"])`, 207},
		{"(Not <urn:example:a[b>)", 412}, {"(Not <https://[::1]/a[b>)", 412},
		{"(Not <https://[::1]/a>)", 207}, {"(Not <urn:example:a%5Bb>)", 207},
		{"(Not <DAV:no-lock>)", 207}, {"(not <DAV:no-lock>)", 207}, {"(nOt <DAV:no-lock>)", 207},
		{"(NOT <" + token + ">)", 412}, {"(<" + strings.ToUpper(token) + ">)", 412},
		{"(<" + token + ">)", 207}, {"(<" + old + ">)", 412}, {"(Not <" + old + "> <" + token + ">)", 207},
		{"<https://reader.example" + peoplePath + "> (<" + old + ">) (<" + token + ">)", 207},
		{"<" + peoplePath + "> (<" + old + ">) <" + peoplePath + "> (<" + token + ">)", 207},
		{"<" + peoplePath + "> (<" + token + ">) <" + peoplePath + "> (Not <bad>)", 412},
		{"<https://other.example" + peoplePath + "> (<" + token + ">)", 412},
		{"<" + homePath + "> (<" + token + ">)", 412}, {"(Not <" + token + ">)", 412},
	} {
		check("REPORT", peoplePath, "", body, condition.status, condition.header)
	}
	check("REPORT", peoplePath, "", body, 412, "(<"+token+">)", "(Not <"+old+"> <"+token+">)")
	path := cardPath(p.VCardUID)
	query, err := AddressbookQueryBody([]PropertyName{GetETagProperty})
	require.NoError(t, err)
	multi, err := AddressbookMultigetBody([]PropertyName{GetETagProperty}, []string{path})
	require.NoError(t, err)
	for _, req := range []struct {
		method, path string
		body         []byte
		status       int
	}{
		{"OPTIONS", peoplePath, nil, 200}, {"GET", path, nil, 200}, {"HEAD", path, nil, 200},
		{"PROPFIND", peoplePath, nil, 207}, {"REPORT", peoplePath, query, 207}, {"REPORT", peoplePath, multi, 207},
	} {
		for input, want := range map[string]int{old: 412, token: req.status} {
			check(req.method, req.path, "1", req.body, want, "<"+peoplePath+"> (<"+input+">)")
		}
	}
	// Initialize separately so this archive has its own signing key even
	// when other fixtures clone a shared template.
	foreign, err := store.Open(t.TempDir() + "/foreign.db")
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, foreign.Close()) })
	require.NoError(t, foreign.InitSchemaContext(ctx))
	serveRequest(t, foreign, "REPORT", peoplePath, "", "", body, 403)
	for _, invalid := range []string{"urn:invalid", token + "x"} {
		b, err := SyncCollectionBody(invalid)
		require.NoError(t, err)
		w := serveRequest(t, st, "REPORT", peoplePath, "", "", b, 403)
		assert.Contains(t, w.Body.String(), "valid-sync-token")
		assert.NotContains(t, w.Body.String(), "multistatus")
	}
	assert.Equal(t, token, syncBook(t, st, "").SyncToken)

	getTag := func() string { return serveRequest(t, st, "GET", path, "", "", nil, 200).Header().Get("ETag") }
	oldTag := getTag()
	_, err = st.UpdatePersonDisplayNameContext(ctx, p.ID, p.Revision, new("Renamed Example"))
	require.NoError(t, err)
	tag := getTag()
	require.NotEqual(t, oldTag, tag)
	body, err = SyncCollectionBody("")
	require.NoError(t, err)
	check("GET", path, "", nil, 200, "(["+tag+"])")
	check("GET", path, "", nil, 412, "(Not ["+tag+"])")
	check("HEAD", path, "", nil, 200, "([W/"+tag+"] Not ["+oldTag+"])")
	check("PROPFIND", path, "", nil, 412, "(["+oldTag+"])")
	check("REPORT", peoplePath, "", body, 412, "(["+tag+"])")
	tagged := "<https://reader.example" + path + "> ([" + tag + "])"
	check("REPORT", peoplePath, "", body, 207, tagged)
	check("REPORT", peoplePath, "", body, 207, "<"+peoplePath+"> (<urn:old>) "+tagged)
	check("REPORT", peoplePath, "", body, 412, "<"+cardPath("missing")+"> (["+tag+"])")
	require.NoError(t, st.DisableCardDAVExport(ctx, p.ID))
	check("REPORT", peoplePath, "", body, 412, tagged)
}
