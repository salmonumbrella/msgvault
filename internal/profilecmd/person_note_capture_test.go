package profilecmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/pkg/client/generated"
)

func TestNoteCaptureCommands(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			assert.Equal(t, "/api/v1/people/7/note-captures", r.URL.Path)
			assert.Equal(t, "proposed", r.URL.Query().Get("status"))
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"captures":[{"id":9,"person_id":7,"status":"proposed","items":[]}]}`)
			return
		}
		assert.Equal(t, http.MethodPost, r.Method)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		switch r.URL.Path {
		case "/api/v1/days/entries/42/capture":
			assert.JSONEq(t, `{"person_id":7}`, string(body))
		case "/api/v1/note-captures/9/decisions":
			assert.JSONEq(t, `{"decisions":[{"item_id":1,"accept":true},{"item_id":3,"accept":true},{"item_id":4,"accept":true,"person_id":17},{"item_id":2,"accept":false},{"item_id":5,"accept":false}]}`, string(body))
		default:
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":9,"entry_id":42,"person_id":7,"status":"proposed","items":[
			{"id":7,"proposal":{"kind":"mention","value":"Sam","quote":"Sam"},"decision":"pending"},
			{"id":1,"proposal":{"kind":"date","date_kind":"birthday","month":5,"day":14,"quote":"Birthday May 14"},"current_value":"--05-15","decision":"pending"}]}`)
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
	assert.Contains(t, out, `1. date birthday May 14 (now May 15) — "Birthday May 14"`)
	assert.Contains(t, out, "msgvault person note decide 9 --accept 7=<person-id>")
	out, err = run("decide", "9", "--accept", "1,3", "--accept", "4=17", "--reject", "2", "--reject", "5", "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"entry_id":42`)
	out, err = run("list", "7", "--status", "proposed")
	require.NoError(t, err, out)
	assert.Contains(t, out, "Capture 9 for person 7 (proposed)")
	out, err = run("list", "7", "--status", "proposed", "--json")
	require.NoError(t, err, out)
	assert.Contains(t, out, `"id":9`)
	for _, args := range [][]string{{"capture", "42"}, {"decide", "9"}, {"decide", "9", "--accept", "4=0"}, {"decide", "9", "--reject", "4=17"}, {"decide", "9", "--accept", "2", "--reject", "2"}} {
		_, err := run(args...)
		assert.Error(t, err)
	}
}

func TestNoteCaptureReviewOutput(t *testing.T) {
	var out strings.Builder
	c := generated.NoteCapture{ID: 9, Status: "reviewed"}
	require.NoError(t, writeNoteCapture(&out, c))
	assert.Contains(t, out.String(), "No details found.")
	assert.NotContains(t, out.String(), "decide")
	out.Reset()
	c.Status = "proposed"
	c.Items = []generated.NoteCaptureItem{
		{ID: 1, Decision: "pending", Proposal: generated.NoteCaptureProposal{Kind: "attribute", Slug: new("how_we_met"), Value: new("At a wedding")}, CurrentValue: new("At a wedding")},
		{ID: 2, Decision: "accepted", Proposal: generated.NoteCaptureProposal{Kind: "attribute", Value: new("new")}, CurrentValue: new("old")},
		{ID: 3, Decision: "pending", Proposal: generated.NoteCaptureProposal{Kind: "contact_frequency", Days: new(int64(90))}, CurrentValue: new("90")},
		{ID: 4, Decision: "pending", Proposal: generated.NoteCaptureProposal{Kind: "date", DateKind: new("birthday"), Month: new(int64(5)), Day: new(int64(14)), Year: new(int64(2000))}, CurrentValue: new("2000-05-14")},
	}
	require.NoError(t, writeNoteCapture(&out, c))
	assert.NotContains(t, out.String(), "(now ")
	assert.Contains(t, out.String(), "May 14, 2000")
	assert.Contains(t, out.String(), "msgvault person note decide 9 --accept 1")
	out.Reset()
	c.Status = "stale"
	c.Items[0].Proposal.Value = new("Wedding\n5. Friend")
	c.Items[0].CurrentValue = new("At\r\nwork")
	require.NoError(t, writeNoteCapture(&out, c))
	assert.Contains(t, out.String(), "Wedding 5. Friend (now At  work)")
	assert.NotContains(t, out.String(), "msgvault person note decide")
	assert.Contains(t, out.String(), "Capture it again")
	out.Reset()
	c = generated.NoteCapture{ID: 9, PersonID: 7, Status: "failed", FailureClass: new("lease_lost")}
	require.NoError(t, writeNoteCapture(&out, c))
	assert.Equal(t, "Capture 9 for person 7 (failed)\nFailure: lease_lost\nCapture the note again.\n", out.String())
}
