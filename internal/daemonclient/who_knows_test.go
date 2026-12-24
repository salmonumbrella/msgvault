package daemonclient

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestFindWhoKnowsMissingRoute(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("topic") == "from:alex" {
			writePeopleBrowserJSON(t, w, http.StatusBadRequest, `{"error":"invalid_parameter","message":"topic must be plain words"}`)
			return
		}
		writePeopleBrowserJSON(t, w, http.StatusBadRequest, `{"error":"invalid_person_id","message":"Person ID must be a positive integer"}`)
	}))
	t.Cleanup(srv.Close)
	client, err := New(Config{URL: srv.URL, AllowInsecure: true})
	require.NoError(t, err)
	_, err = client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "orchids"})
	assert.ErrorContains(t, err, "update and restart")
	_, err = client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "from:alex"})
	assert.ErrorContains(t, err, "topic must be plain words")
}

func TestFindWhoKnowsRetriesBusy(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			writePeopleBrowserJSON(t, w, http.StatusServiceUnavailable, `{"error":"operation_in_progress","message":"sync in progress"}`)
			return
		}
		writePeopleBrowserJSON(t, w, http.StatusOK, `{"topic":"orchids","people":[],"unsaved_contacts":[],"limits":[]}`)
	}))
	t.Cleanup(srv.Close)
	client, err := New(Config{URL: srv.URL, AllowInsecure: true})
	require.NoError(t, err)
	response, err := client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "orchids"})
	require.NoError(t, err)
	assert.Equal(t, "orchids", response.JSON200.Topic)
	assert.Equal(t, int32(2), calls.Load())
}
