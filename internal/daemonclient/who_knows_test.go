package daemonclient

import (
	"net/http"
	"net/http/httptest"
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
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	client, err := New(Config{URL: srv.URL, AllowInsecure: true})
	require.NoError(t, err)
	_, err = client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "orchids"})
	assert.ErrorContains(t, err, "update and restart")
	_, err = client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "from:alex"})
	assert.ErrorContains(t, err, "topic must be plain words")
}
