package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/carddav"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

type pausedDAVWriter struct {
	*httptest.ResponseRecorder

	onWrite func()
}

func (w *pausedDAVWriter) Write(p []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
		w.onWrite = nil
	}
	n, err := w.ResponseRecorder.Write(p)
	if err != nil {
		return n, fmt.Errorf("record DAV response: %w", err)
	}
	return n, nil
}

func TestCardDAVServeRouter(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: "Reader Example"})
	require.NoError(t, err)
	cfg := &config.Config{Server: config.ServerConfig{APIKey: "owner", RateLimitBurst: 100}}
	gate := NewSerialOperationGate()
	pending, failed := false, false
	srv := NewServerWithOptions(ServerOptions{
		Config: cfg, Store: &mockStore{}, Logger: testLogger(), CardDAV: &CardDAVController{store: st},
		OperationGate: gate, ArchiveUpgradePending: func() bool { return pending }, ArchiveUpgradeFailed: func() bool { return failed },
	})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(ctx))) })
	var device CardDAVDeviceResponse
	call := func(method, path, auth, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:1234"
		r.Header.Set("Content-Type", "application/json")
		switch auth {
		case "owner":
			r.Header.Set("X-Api-Key", "owner")
		case "device":
			r.SetBasicAuth(device.DeviceID, device.Password)
		case "wrong":
			r.SetBasicAuth(device.DeviceID, "wrong")
		}
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)
		require.Equal(t, status, w.Code, w.Body.String())
		return w
	}
	const devices = "/api/v1/carddav/serve/devices"
	const discovery = "/.well-known/carddav"
	const people = "/dav/books/people/"
	syncBody, err := carddav.SyncCollectionBody("")
	require.NoError(t, err)
	call("REPORT", people, "device", string(syncBody), 404)
	call("GET", discovery, "", "", 404)
	call("PROPFIND", "/dav/", "owner", "", 404)
	cfg.Server.CardDAVServe = true
	assert.Equal(t, "/dav/", call("PROPFIND", discovery, "", "", 307).Header().Get("Location"))
	pending = true
	release, ok := gate.BeginLabeledWorkContext(ctx, "archive upgrade")
	require.True(t, ok)
	func() {
		defer release()
		call("OPTIONS", "/dav/", "", "", 503)
		for _, resp := range []*httptest.ResponseRecorder{
			call("POST", devices, "owner", "", 503),
			call("GET", "/api/v1/carddav/serve/people/11/preview", "owner", "", 503),
			call("POST", "/api/v1/carddav/serve/people/11", "owner", "{}", 503),
		} {
			assert.Contains(t, resp.Body.String(), "carddav_paused_for_upgrade")
		}
	}()
	call("OPTIONS", "/dav/", "", "", 503)
	pending = false
	failed = true
	call("OPTIONS", "/dav/", "", "", 503)
	failed = false
	call("OPTIONS", "/dav/", "", "", 401)
	call("OPTIONS", "/dav/", "owner", "", 401)
	issued := call("POST", devices, "owner", "", 200)
	assert.Equal(t, "no-store", issued.Header().Get("Cache-Control"))
	require.NoError(t, json.Unmarshal(issued.Body.Bytes(), &device))
	require.NotEmpty(t, device.Password)
	require.NotEmpty(t, device.DeviceID)
	list := call("GET", devices, "owner", "", 200)
	assert.Contains(t, list.Body.String(), device.DeviceID)
	assert.NotContains(t, list.Body.String(), device.Password)
	call("GET", devices, "device", "", 401)
	call("OPTIONS", "/dav/", "wrong", "", 401)
	assert.Contains(t, call("OPTIONS", "/dav/", "device", "", 200).Header().Get("DAV"), "addressbook")
	control := fmt.Sprintf("/api/v1/carddav/serve/people/%d", person.ID)
	path := "/dav/books/people/" + person.VCardUID + ".vcf"
	call("GET", path, "device", "", 404)
	for _, body := range []string{"null", `{"approval_token":null}`, `{"approval_token":42}`} {
		call("POST", control, "owner", body, 400)
	}
	call("GET", path, "device", "", 404)
	call("POST", control, "owner", "{}", 200)
	call("GET", path, "device", "", 200)
	ms, err := carddav.ParseMultiStatus(call("REPORT", people, "device", string(syncBody), 207).Body.Bytes(), carddav.DefaultXMLLimits())
	require.NoError(t, err)
	require.NotEmpty(t, ms.SyncToken)
	syncBody, err = carddav.SyncCollectionBody(ms.SyncToken)
	require.NoError(t, err)
	first := device
	require.NoError(t, json.Unmarshal(call("POST", devices, "owner", "", 200).Body.Bytes(), &device))
	denied := call("REPORT", people, "device", string(syncBody), 403)
	assert.Contains(t, denied.Body.String(), "valid-sync-token")
	call("POST", devices+"/revoke", "owner", fmt.Sprintf(`{"device_id":%q}`, device.DeviceID), 200)
	device = first
	call("REPORT", people, "device", string(syncBody), 207)
	call("DELETE", control, "owner", "", 200)
	call("GET", path, "device", "", 404)
	call("DELETE", control, "owner", "", 200)
	call("DELETE", control+"0", "owner", "", 404)
	var preview carddav.ExportPreview
	require.NoError(t, json.Unmarshal(call("GET", control+"/preview", "owner", "", 200).Body.Bytes(), &preview))
	call("POST", control, "owner", `{"approval_token":"stale"}`, 409)
	call("POST", control, "owner", fmt.Sprintf(`{"approval_token":%q}`, preview.ApprovalToken), 200)
	for _, method := range []string{"PUT", "DELETE", "MKCOL", "PROPPATCH", "MOVE", "COPY", "POST", "MKCALENDAR"} {
		call(method, path, "device", "unwanted edit", 403)
	}
	get := call("GET", path, "device", "", 200)
	assert.Equal(t, preview.VCard, get.Body.String())
	assert.Equal(t, "no-store", get.Header().Get("Cache-Control"))
	_, err = st.AppendPersonNoteContext(ctx, store.PersonNoteAppendInput{PersonID: person.ID, Text: "Review this note", Source: store.ProvenanceExtraction, Confidence: new(0.99)})
	require.NoError(t, err)
	call("GET", path, "device", "", 404)
	var pendingList CardDAVDevicesResponse
	require.NoError(t, json.Unmarshal(call("GET", devices, "owner", "", 200).Body.Bytes(), &pendingList))
	assert.Equal(t, []int64{person.ID}, pendingList.PendingReviewPersonIDs)
	call("DELETE", control, "owner", "", 200)
	assert.JSONEq(t, fmt.Sprintf(`{"devices":[%q],"pending_review_person_ids":[]}`, device.DeviceID), call("GET", devices, "owner", "", 200).Body.String())
	call("POST", devices+"/revoke", "owner", fmt.Sprintf(`{"device_id":%q}`, device.DeviceID+" "), 404)
	call("OPTIONS", "/dav/", "device", "", 200)
	// Pause delivery inside Write. The owner must be able to revoke the
	// device before the reader accepts even the first response bytes.
	r := httptest.NewRequestWithContext(ctx, "PROPFIND", "/dav/", nil)
	r.SetBasicAuth(device.DeviceID, device.Password)
	w := &pausedDAVWriter{ResponseRecorder: httptest.NewRecorder(), onWrite: func() {
		label, _, held := gate.Holder()
		require.False(t, held, label)
		call("POST", devices+"/revoke", "owner", fmt.Sprintf(`{"device_id":%q}`, device.DeviceID), 200)
	}}
	srv.Router().ServeHTTP(w, r)
	require.Equal(t, 207, w.Code)
	require.Nil(t, w.onWrite)
	call("REPORT", people, "device", string(syncBody), 401)
	call("OPTIONS", "/dav/", "device", "", 401)
}

func TestCardDAVServeLoopbackRateLimit(t *testing.T) {
	cfg := &config.Config{Server: config.ServerConfig{CardDAVServe: true, RateLimitRPS: 0.01, RateLimitBurst: 1}}
	srv := NewServerWithOptions(ServerOptions{Config: cfg, Store: &mockStore{}, Logger: testLogger(), CardDAV: &CardDAVController{store: testutil.NewTestStore(t)}})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	for _, status := range []int{401, 429} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodOptions, "/dav/", nil)
		r.RemoteAddr = "127.0.0.1:1234"
		w := httptest.NewRecorder()
		srv.Router().ServeHTTP(w, r)
		assert.Equal(t, status, w.Code)
	}
}

type cancelAfterDAVMember struct {
	*httptest.ResponseRecorder

	cancel context.CancelFunc
}

func (w cancelAfterDAVMember) Write(p []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(p)
	if strings.Contains(w.Body.String(), "</response>") {
		w.cancel()
	}
	if err != nil {
		return n, fmt.Errorf("record DAV response: %w", err)
	}
	return n, nil
}

func TestCardDAVServeRouterAbortsInterruptedReport(t *testing.T) {
	ctx := t.Context()
	st := testutil.NewTestStore(t)
	for _, name := range []string{"First Example", "Second Example"} {
		person, err := st.CreateStandalonePersonContext(ctx, store.PersonCreateInput{Name: name})
		require.NoError(t, err)
		_, err = carddav.ReviewExport(ctx, st, person.ID, true, "")
		require.NoError(t, err)
	}
	id, password, err := st.IssueCardDAVDevice(ctx)
	require.NoError(t, err)
	cfg := &config.Config{Server: config.ServerConfig{CardDAVServe: true}}
	srv := NewServerWithOptions(ServerOptions{Config: cfg, Store: &mockStore{}, Logger: testLogger(), CardDAV: &CardDAVController{store: st}})
	t.Cleanup(func() { require.NoError(t, srv.Shutdown(context.WithoutCancel(ctx))) })
	query, err := carddav.AddressbookQueryBody([]carddav.PropertyName{carddav.GetETagProperty})
	require.NoError(t, err)
	syncBody, err := carddav.SyncCollectionBody("")
	require.NoError(t, err)
	for depth, body := range map[string][]byte{"0": syncBody, "1": query} {
		read, cancel := context.WithCancel(ctx)
		t.Cleanup(cancel)
		r := httptest.NewRequestWithContext(read, "REPORT", "/dav/books/people/", strings.NewReader(string(body)))
		r.Header.Set("Depth", depth)
		r.SetBasicAuth(id, password)
		w := cancelAfterDAVMember{httptest.NewRecorder(), cancel}
		require.PanicsWithValue(t, http.ErrAbortHandler, func() { srv.Router().ServeHTTP(w, r) })
		assert.Equal(t, 207, w.Code)
		assert.Equal(t, 1, strings.Count(w.Body.String(), "</response>"))
	}
}

func TestRecoverMiddlewarePropagatesWrappedAbort(t *testing.T) {
	srv := &Server{logger: testLogger()}
	handler := srv.recoverMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic(fmt.Errorf("interrupted DAV response: %w", http.ErrAbortHandler))
	}))
	require.PanicsWithValue(t, http.ErrAbortHandler, func() {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/dav/", nil))
	})
}
