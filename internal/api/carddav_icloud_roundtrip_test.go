package api

import (
	"context"
	"encoding/xml"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/carddav"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/daemonclient"
	"go.kenn.io/msgvault/internal/mcp"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/pkg/client/generated"
)

const appleBookPath = "/123456/carddavhome/card/"

// One contact in an already discovered collection. The partition, authentication
// and TLS discovery tests live in internal/carddav. All dials here go to loopback.
type appleBook struct {
	mu                  sync.Mutex
	href, body, etag    string
	puts, gets, queries int
}

func (b *appleBook) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch r.Method {
	case "REPORT":
		// This collection advertises no sync token or multiget. Both ordinary
		// and forced syncs must query the collection for a complete snapshot.
		var query struct {
			XMLName xml.Name `xml:"urn:ietf:params:xml:ns:carddav addressbook-query"`
			Prop    struct {
				ETag *struct{} `xml:"DAV: getetag"`
				Data *struct{} `xml:"urn:ietf:params:xml:ns:carddav address-data"`
			} `xml:"DAV: prop"`
			Filter *struct {
				Contents string `xml:",innerxml"`
			} `xml:"urn:ietf:params:xml:ns:carddav filter"`
			Other []xml.Name `xml:",any"`
		}
		if r.URL.RequestURI() != appleBookPath || r.Header.Get("Depth") != "1" || xml.NewDecoder(r.Body).Decode(&query) != nil ||
			query.Prop.ETag == nil || query.Prop.Data == nil || query.Filter == nil || strings.TrimSpace(query.Filter.Contents) != "" || len(query.Other) > 0 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.queries++
		var members string
		if b.body != "" {
			members = testutil.DAVPropResponse(b.href, "<D:getetag>"+b.etag+"</D:getetag><C:address-data>"+html.EscapeString(b.body)+"</C:address-data>")
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		_, _ = io.WriteString(w, testutil.DAVMultiStatus(members, "urn:ietf:params:xml:ns:carddav"))
	case http.MethodGet:
		b.gets++
		if r.URL.Path != b.href {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", b.etag)
		w.Header().Set("Content-Type", "text/vcard")
		_, _ = io.WriteString(w, b.body)
	case http.MethodPut:
		b.puts++
		create := b.body == "" && r.Header.Get("If-None-Match") == "*" && strings.HasPrefix(r.URL.Path, appleBookPath)
		update := b.body != "" && r.URL.Path == b.href && r.Header.Get("If-Match") == b.etag
		if !create && !update {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		data, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		b.href, b.body, b.etag = r.URL.Path, string(data), `"created"`
		if update {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusCreated)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (b *appleBook) snapshot() (string, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.body, b.puts
}

func (b *appleBook) syncBook(t *testing.T, client *daemonclient.Client, full bool) {
	t.Helper()
	b.mu.Lock()
	before := b.queries
	b.mu.Unlock()
	result, err := client.SyncCardDAV(t.Context(), full, nil)
	require.NoError(t, err)
	require.Equal(t, int64(1), result.Books)
	b.mu.Lock()
	defer b.mu.Unlock()
	require.Equal(t, before+1, b.queries)
}

func appleMapping(t *testing.T, st *store.Store, bookID, personID int64, uid string) int64 {
	t.Helper()
	mappings, err := st.ListCardDAVResourcesContext(t.Context(), bookID)
	require.NoError(t, err)
	require.Len(t, mappings, 1)
	assert.Equal(t, &personID, mappings[0].PersonID)
	assert.Equal(t, uid, mappings[0].RemoteUID)
	return mappings[0].ID
}

func appleDaemon(t *testing.T, remote *appleBook) (*daemonclient.Client, *store.Store, *carddav.Service, int64) {
	t.Helper()
	server := httptest.NewServer(remote)
	t.Cleanup(server.Close)
	origin := &url.URL{Scheme: "http", Host: "203.0.113.7"}
	dav, err := carddav.NewClient(carddav.ClientOptions{
		CredentialOrigin: origin,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		},
	})
	require.NoError(t, err)
	st := testutil.NewTestStore(t)
	base := origin.String()
	_, books, err := st.ReplaceCardDAVDiscoveryContext(t.Context(), store.CardDAVDiscoveryInput{
		BaseURL: base, Username: "synthetic", PrincipalURL: base + "/123456/principal/", HomeURL: base + "/123456/carddavhome/",
		Books: []store.CardDAVDiscoveredBook{{
			CanonicalURL: base + appleBookPath, DisplayName: "Contacts",
			SupportedVCardVersions: []string{"3.0"}, CanCreate: new(true), CanUpdate: new(true), CanDelete: new(true),
		}},
	})
	require.NoError(t, err)
	require.Len(t, books, 1)
	svc := carddav.NewService(st, dav)
	cfg := &config.Config{HomeDir: t.TempDir()}
	cfg.Data.DataDir = cfg.HomeDir
	daemon := httptest.NewServer(NewServerWithOptions(ServerOptions{
		Config: cfg, Store: st, Logger: testLogger(), CardDAV: &CardDAVController{service: svc},
	}).Router())
	t.Cleanup(daemon.Close)
	client, err := daemonclient.New(daemonclient.Config{URL: daemon.URL, AllowInsecure: true, HTTPClient: daemon.Client()})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, client.Close()) })
	return client, st, svc, books[0].ID
}

func appleContact(t *testing.T, st *store.Store, name, phone string) store.Person {
	t.Helper()
	people, err := st.ListPersonsContext(t.Context())
	require.NoError(t, err)
	require.Len(t, people, 1)
	assert.Equal(t, new(name), people[0].DisplayName)
	points, err := st.ListPersonContactPointsContext(t.Context(), people[0].ID, true)
	require.NoError(t, err)
	require.Len(t, points, 1)
	assert.Equal(t, store.ContactAddressPhone, points[0].AddressKind)
	assert.Equal(t, phone, points[0].OriginalValue)
	return people[0]
}

func TestICloudRoundTripIPhone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const uid = "4F0BF49D-11CE-46F8-91EA-30FA190DB238"
	remote := &appleBook{href: appleBookPath + uid + ".vcf", etag: `"phone-1"`,
		body: "BEGIN:VCARD\r\nVERSION:3.0\r\nPRODID:-//Apple Inc.//iPhone OS 18.0//EN\r\n" +
			"N:Example;Casey;;;\r\nFN:Casey Example\r\nTEL;type=CELL;type=VOICE;type=pref:+12025550123\r\nUID:" + uid + "\r\nEND:VCARD\r\n"}
	client, st, svc, bookID := appleDaemon(t, remote)
	var person store.Person
	var mappingID int64
	for _, full := range []bool{true, false, true} {
		remote.syncBook(t, client, full)
		current := appleContact(t, st, "Casey Example", "+12025550123")
		if person.ID != 0 {
			assert.Equal(t, person.ID, current.ID)
			assert.Equal(t, person.VCardUID, current.VCardUID)
		}
		id := appleMapping(t, st, bookID, current.ID, uid)
		if mappingID != 0 {
			assert.Equal(t, mappingID, id)
		}
		mappingID = id
		person = current
	}
	_, puts := remote.snapshot()
	require.Zero(t, puts)
	// Both edits start at the same version. Keep both names for conflict review.
	require.NoError(t, svc.PublishPerson(ctx, person.ID))
	_, baseline := remote.snapshot()
	personNow, err := st.GetPersonContext(ctx, person.ID)
	require.NoError(t, err)
	_, err = st.UpdatePersonDisplayNameContext(ctx, person.ID, personNow.Revision, new("Casey Local"))
	require.NoError(t, err)
	remote.mu.Lock()
	remote.body = strings.ReplaceAll(remote.body, "Casey Example", "Casey Remote")
	remote.etag = `"phone-2"`
	remote.mu.Unlock()
	remote.syncBook(t, client, true)
	conflicts, err := svc.ListConflicts(ctx)
	require.NoError(t, err)
	require.Len(t, conflicts, 1)
	// The imported formatted name remains a saved name. The local display
	// label lives on the person and does not replace that saved vCard field.
	assert.Contains(t, string(conflicts[0].LocalBody), "FN:Casey Example")
	assert.Contains(t, string(conflicts[0].RemoteBody), "Casey Remote")
	assert.Equal(t, person.ID, appleContact(t, st, "Casey Local", "+12025550123").ID)
	_, puts = remote.snapshot()
	assert.Equal(t, baseline, puts)
}

func appleMCP(t *testing.T, client *daemonclient.Client, bookID int64, backend mcp.PersonCardDAVBackend) *sdkmcp.ClientSession {
	t.Helper()
	ctx := t.Context()
	engine := daemonclient.NewEngineAdapter(client)
	people := daemonclient.NewPeopleBrowser(engine)
	opts := mcp.ServeOptions{Engine: engine, PersonCreator: people, ContactIdentity: people, PersonCardDAV: backend,
		AllowProfileWrites: true, AllowCardDAVWrites: true, AutoPublishContactBook: bookID}
	ct, sv := sdkmcp.NewInMemoryTransports()
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mcp.ServeTransport(runCtx, opts, sv) }()
	t.Cleanup(func() { cancel(); <-done })
	session, err := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, session.Close()) })
	return session
}

func TestICloudRoundTripMCP(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	remote := &appleBook{}
	client, st, svc, bookID := appleDaemon(t, remote)
	session := appleMCP(t, client, bookID, client)
	result, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: mcp.ToolCreatePerson, Arguments: map[string]any{
		"name": "Robin Example", "phones": []any{map[string]any{"value": "+12025550124", "type": "cell"}},
	}})
	require.NoError(t, err)
	require.False(t, result.IsError, "%v", result.Content)
	person := appleContact(t, st, "Robin Example", "+12025550124")
	remote.syncBook(t, client, false)
	require.ErrorIs(t, svc.PublishPerson(ctx, person.ID), store.ErrCardDAVInferenceReviewRequired)
	preview, err := client.PreviewCardDAVPublication(ctx, person.ID)
	require.NoError(t, err)
	require.True(t, preview.ReviewRequired)
	require.Contains(t, preview.Vcard, "FN:Robin Example")
	require.Contains(t, preview.Vcard, "+12025550124")
	_, puts := remote.snapshot()
	require.Zero(t, puts)

	_, err = client.ApproveCardDAVPublication(ctx, person.ID, preview.ApprovalToken)
	require.NoError(t, err)
	mappingID := appleMapping(t, st, bookID, person.ID, person.VCardUID)
	for _, full := range []bool{false, true} {
		remote.syncBook(t, client, full)
		assert.Equal(t, mappingID, appleMapping(t, st, bookID, person.ID, person.VCardUID))
		assert.Equal(t, person.ID, appleContact(t, st, "Robin Example", "+12025550124").ID)
	}
	body, puts := remote.snapshot()
	assert.Equal(t, 1, puts)
	assert.Contains(t, body, "VERSION:3.0")
	assert.Contains(t, body, "UID:"+person.VCardUID)
	assert.Contains(t, body, "FN:Robin Example")
	assert.Contains(t, body, "TEL;TYPE=cell:+12025550124")
}

// Interleave another writer exactly at a daemon boundary.
type contactRace struct {
	*daemonclient.Client

	store *store.Store
	stage string
}

func (r contactRace) PreviewCardDAVPublication(ctx context.Context, id int64) (*generated.CardDAVPublicationPreviewResponse, error) {
	if r.stage == "before preview" {
		if err := r.addNote(ctx, id); err != nil {
			return nil, err
		}
	}
	return r.Client.PreviewCardDAVPublication(ctx, id)
}

func (r contactRace) ApproveCardDAVPublication(ctx context.Context, id int64, token string) (*generated.CardDAVPublicationResponse, error) {
	if r.stage == "after preview" {
		if err := r.addNote(ctx, id); err != nil {
			return nil, err
		}
	}
	return r.Client.ApproveCardDAVPublication(ctx, id, token)
}

func (r contactRace) addNote(ctx context.Context, id int64) error {
	_, err := r.store.AppendPersonNoteContext(ctx, store.PersonNoteAppendInput{
		PersonID: id, Text: "Private note", Source: store.ProvenanceExtraction, Confidence: new(0.99),
	})
	return err
}

func TestICloudRoundTripAutoPublish(t *testing.T) {
	for _, stage := range []string{"approved", "other book", "before preview", "after preview"} {
		t.Run(stage, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			remote := &appleBook{}
			client, st, _, bookID := appleDaemon(t, remote)
			if stage == "other book" {
				bookID++
			}
			session := appleMCP(t, client, bookID, contactRace{client, st, stage})
			args := &sdkmcp.CallToolParams{Name: mcp.ToolCreateAndPublishContact, Arguments: map[string]any{
				"name": "Taylor Example", "phone": "+1 (202) 555-0125",
			}}
			if stage == "approved" {
				for _, bad := range []map[string]any{
					{"name": "Taylor Example"},
					{"name": "Taylor Example", "phone": 42},
					{"name": "Taylor Example", "phone": "2025550125"},
					{"name": "Taylor Example", "phone": "+12025550125 ext 7"},
					{"name": "Taylor Example", "phone": "+1-800-FLOWERS-5550125"},
					{"name": "Taylor Example", "phone": "+44 (0)7700 900123"},
					{"name": " ", "phone": "+12025550125"},
					{"name": "Taylor Example", "phone": "+12025550125", "note": "private"},
					{"name": "Taylor Example", "phone": "+12025550125", "source": "user"},
					{"name": "Taylor Example", "phone": "+12025550125", "if_exists": "return"},
				} {
					denied, err := session.CallTool(ctx, &sdkmcp.CallToolParams{Name: mcp.ToolCreateAndPublishContact, Arguments: bad})
					require.NoError(t, err)
					require.True(t, denied.IsError)
				}
				people, err := st.ListPersonsContext(ctx)
				require.NoError(t, err)
				require.Empty(t, people)
			}
			result, err := session.CallTool(ctx, args)
			require.NoError(t, err)
			person := appleContact(t, st, "Taylor Example", "+1 (202) 555-0125")
			if stage != "approved" {
				require.True(t, result.IsError)
				require.NotEmpty(t, result.Content)
				content, ok := result.Content[0].(*sdkmcp.TextContent)
				require.True(t, ok)
				msg := content.Text
				assert.Contains(t, msg, "Saved person")
				assert.NotContains(t, msg, "Private note")
				if stage != "other book" {
					notes, err := st.ListPersonAttributeValuesContext(ctx, person.ID, store.PersonAttributeQuery{DefinitionSlug: store.AttributeSlugNotes})
					require.NoError(t, err)
					require.Len(t, notes, 1)
				}
				_, puts := remote.snapshot()
				assert.Zero(t, puts)
				return
			}
			require.False(t, result.IsError, "%v", result.Content)
			body, puts := remote.snapshot()
			assert.Equal(t, 1, puts)
			remote.mu.Lock()
			gets := remote.gets
			remote.mu.Unlock()
			assert.Positive(t, gets)
			assert.Contains(t, body, "UID:"+person.VCardUID)
			assert.Contains(t, body, "FN:Taylor Example")
			assert.Contains(t, body, "TEL;TYPE=cell:+12025550125")
			retry, err := session.CallTool(ctx, args)
			require.NoError(t, err)
			assert.True(t, retry.IsError)
			mappingID := appleMapping(t, st, bookID, person.ID, person.VCardUID)
			for _, full := range []bool{false, true} {
				remote.syncBook(t, client, full)
				assert.Equal(t, mappingID, appleMapping(t, st, bookID, person.ID, person.VCardUID))
				assert.Equal(t, person.ID, appleContact(t, st, "Taylor Example", "+1 (202) 555-0125").ID)
			}
			_, puts = remote.snapshot()
			assert.Equal(t, 1, puts)
		})
	}
}
