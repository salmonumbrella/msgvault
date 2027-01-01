package profilecmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNoteCaptureCommands(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		switch r.URL.Path {
		case "/api/v1/days/entries/42/capture":
			assert.JSONEq(t, `{"person_id":7}`, string(body))
		case "/api/v1/note-captures/9/decisions":
			assert.JSONEq(t, `{"decisions":[{"item_id":1,"accept":true},{"item_id":3,"accept":true},{"item_id":4,"accept":true,"person_id":17},{"item_id":2,"accept":false}]}`, string(body))
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":9,"entry_id":42,"person_id":7,"status":"proposed","items":[{"id":1,"proposal":{"kind":"date","date_kind":"birthday","month":5,"day":14,"quote":"Birthday May 14"},"current_value":"--05-15","decision":"pending"}]}`)
	}))
	t.Cleanup(server.Close)
	run := func(args ...string) (string, error) {
		cmd := testRuntime(server.URL).Note()
		var buf bytes.Buffer
		cmd.SetArgs(args)
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		err := cmd.ExecuteContext(t.Context())
		return buf.String(), err
	}
	out, err := run("capture", "42", "--person", "7")
	require.NoError(t, err, out)
	assert.Contains(t, out, "Capture 9")
	assert.Contains(t, out, `1. date birthday 05-14 (now --05-15) — "Birthday May 14"`)
	out, err = run("decide", "9", "--accept", "1,3,4=17", "--reject", "2", "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"entry_id":42`)
	for _, args := range [][]string{{"capture", "42"}, {"decide", "1"}, {"decide", "1", "--accept", "4=0"}, {"decide", "1", "--reject", "4=17"}, {"decide", "1", "--accept", "2", "--reject", "2"}} {
		_, err := run(args...)
		assert.Error(t, err)
	}
}
