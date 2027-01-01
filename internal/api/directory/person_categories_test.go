package directory_test

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/api/apitest"
	"go.kenn.io/msgvault/internal/store"
)

func TestPersonCategoriesHTTP(t *testing.T) {
	t.Parallel()
	server, st := newProfileTestServer(t)
	_, err := st.AddPersonCategoryContext(t.Context(), seedAPIPerson(t, st), store.PersonCategoryInput{
		OriginalValue: "VC", Envelope: store.ValueEnvelopeInput{Source: store.ProvenanceUser},
	})
	require.NoError(t, err)
	const path = "/api/v1/people/categories"
	list := func(want string) {
		t.Helper()
		w := apitest.DoRequest(t, server, http.MethodGet, path, nil, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, want, w.Body.String())
	}
	list(`{"categories":[{"value":"VC","person_count":1}]}`)
	for _, tc := range []struct {
		action, body string
		status       int
		code         string
	}{
		{"rename", `{"from":" ","to":"Investor"}`, 400, "invalid_category"},
		{"rename", `{"from":"vc","to":""}`, 400, "invalid_category"},
		{"delete", `{"value":" "}`, 400, "invalid_category"},
		{"rename", `{"from":"vc","to":"Investor"}`, 200, ""},
		{"rename", `{"from":"vc","to":"Angel"}`, 404, "person_category_not_found"},
		{"delete", `{"value":"investor"}`, 200, ""},
		{"delete", `{"value":"investor"}`, 404, "person_category_not_found"},
	} {
		w := apitest.DoRequest(t, server, http.MethodPost, path+"/"+tc.action, []byte(tc.body), nil)
		require.Equal(t, tc.status, w.Code, w.Body.String())
		if tc.code == "" {
			assert.JSONEq(t, `{"affected_people":1}`, w.Body.String())
		} else {
			assert.Equal(t, tc.code, apitest.DecodeErrorEnvelope(t, w).Error)
		}
	}
	list(`{"categories":[]}`)

	limited := newDirectoryHTTPServer(t, struct{ api.MessageStore }{st}).Router()
	w := apitest.DoRequest(t, limited, http.MethodGet, path, nil, nil)
	assert.Equal(t, http.StatusServiceUnavailable, w.Code)
}
