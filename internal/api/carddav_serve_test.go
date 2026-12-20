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
	call("GET", discovery, "", "", 404)
	call("PROPFIND", "/dav/", "owner", "", 404)
	cfg.Server.CardDAVServe = true
	assert.Equal(t, "/dav/", call("PROPFIND", discovery, "", "", 307).Header().Get("Location"))
	pending = true
	release, ok := gate.BeginLabeledWorkContext(ctx, "archive upgrade")
	require.True(t, ok)
	func() {
		defer release()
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
	call("DELETE", control, "owner", "", 200)
	call("GET", path, "device", "", 404)
	call("POST", devices+"/revoke", "owner", fmt.Sprintf(`{"device_id":%q}`, device.DeviceID), 200)
	call("OPTIONS", "/dav/", "device", "", 401)
	for _, op := range []string{"issueCardDAVDevice", "listCardDAVDevices", "revokeCardDAVDevice", "previewCardDAVExport", "enableCardDAVExport", "disableCardDAVExport"} {
		policy, ok := operationPolicies[op]
		assert.True(t, ok, op)
		assert.Equal(t, OperationPolicy{}, policy)
	}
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
