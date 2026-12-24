package daemonclient

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestFindWhoKnowsMissingRoute(t *testing.T) {
	client := newGeneratedClientAdapterStore(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("topic") == "from:alex" {
			writePeopleBrowserJSON(t, w, http.StatusBadRequest, `{"error":"invalid_parameter","message":"topic must be plain words"}`)
			return
		}
		writePeopleBrowserJSON(t, w, http.StatusBadRequest, `{"error":"invalid_person_id","message":"Person ID must be a positive integer"}`)
	})
	_, err := client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "orchids"})
	require.ErrorContains(t, err, "update and restart")
	_, err = client.FindWhoKnows(t.Context(), generated.FindPeopleWhoKnowQuery{Topic: "from:alex"})
	assert.ErrorContains(t, err, "topic must be plain words")
}
