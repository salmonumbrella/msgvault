package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/kataevidence"
	"go.kenn.io/msgvault/internal/kataissues"
	"go.kenn.io/msgvault/internal/peoplesweep"
	"go.kenn.io/msgvault/internal/personagenda"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/taskclient"
	"go.kenn.io/msgvault/internal/testutil/katatest"
	"go.kenn.io/msgvault/internal/testutil/storetest"
)

type filingFixture struct {
	*loopFixture

	ops      KataIssueOperations
	client   *taskclient.KataClient
	endpoint katatest.Endpoint
	server   *httptest.Server
}

func newFilingFixture(t *testing.T) *filingFixture {
	t.Helper()
	l := newLoopFixture(t)
	native := katatest.New(t)
	server := httptest.NewServer(native.Service.Handler())
	t.Cleanup(server.Close)
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	cfg.Integrations.Kata = config.TaskIntegrationConfig{Enabled: true, Endpoint: server.URL, APIKey: katatest.Token, DefaultProject: katatest.Project}
	l.router = NewServerWithOptions(ServerOptions{Config: cfg, OperationGate: NewSerialOperationGate(), Store: l.f.Store, Scheduler: newMockScheduler(), Logger: testLogger()}).Router()
	client, err := connectKata(t.Context(), cfg.Integrations.Kata)
	require.NoError(t, err)
	return &filingFixture{l, newKataIssueBackend(cfg, l.f.Store, testLogger()), client, native.Endpoint(server), server}
}

func (l *loopFixture) file(t *testing.T, id any, status int) FileLoopResponse {
	t.Helper()
	w := l.do(t, "POST", fmt.Sprintf("/api/v1/loops/%v/kata-issue", id), "")
	require.Equal(t, status, w.Code, w.Body.String())
	var out FileLoopResponse
	switch status {
	case 200:
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NotEmpty(t, out.Issue.UID)
	case 404:
		assert.Contains(t, w.Body.String(), "loop_not_found")
	}
	return out
}

func (l *filingFixture) savePerson(t *testing.T, address string) *store.Person {
	t.Helper()
	p, _, err := l.f.Store.CreatePersonFromParticipant(l.f.EnsureParticipant(address, "", "example.test"))
	require.NoError(t, err)
	return p
}

func TestFileLoopIncludesQuestionPast1000Characters(t *testing.T) {
	l := newFilingFixture(t)
	const question = "Can you confirm the delivery date?"
	id := l.f.PersistEmail(storetest.EmailSpec{
		Thread: "delivery", From: "alex@example.test", To: []string{storetest.OwnerAddress},
		Body:   strings.Repeat("Delivery update. ", 60) + question,
		SentAt: time.Now().UTC().Add(-48 * time.Hour),
	})
	filed := l.file(t, id, 200)
	task, err := l.client.GetTask(t.Context(), katatest.Project, filed.Issue.Ref)
	require.NoError(t, err)
	require.Contains(t, task.Body, question)
}

func TestFileLoop(t *testing.T) {
	l := newFilingFixture(t)
	person := l.savePerson(t, "alex@example.test")
	first := l.file(t, l.owed, 200)
	var saved int
	require.NoError(t, l.f.Store.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM loop_message_evidence").Scan(&saved))
	assert.Positive(t, saved)
	assert.False(t, first.AlreadyFiled)
	assert.False(t, first.CheckIncomplete)
	assert.Equal(t, "Reply to alex@example.test: Contract draft", first.Issue.Title)
	items := l.list(t, "").Items
	require.Len(t, items, 2)
	waiting := l.file(t, items[0].AnchorMessageID, 200)
	assert.Equal(t, "Waiting on sam@example.test: Lunch Friday?", waiting.Issue.Title)
	issues, _, err := l.ops.Find(t.Context(), l.owed, 0)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, first.Issue.UID, issues[0].UID)
	task, err := l.client.GetTask(t.Context(), katatest.Project, first.Issue.Ref)
	require.NoError(t, err)
	assert.Contains(t, task.Body, "Can you send the contract?")
	uids, err := personagenda.PersonUIDs(t.Context(), l.f.Store, person.ID)
	require.NoError(t, err)
	tasks, err := l.client.ListPersonTasks(t.Context(), katatest.Project, uids[0], 10)
	require.NoError(t, err)
	require.Len(t, tasks, 1)
	assert.Equal(t, first.Issue.UID, tasks[0].UID)
}

func (l *filingFixture) answer() {
	l.f.PersistEmail(storetest.EmailSpec{Thread: "owed", From: storetest.OwnerAddress, To: []string{"alex@example.test"}, Body: "Here it is.", SentAt: time.Now().UTC()})
}

func (l *filingFixture) move(t *testing.T, id int64) {
	t.Helper()
	_, err := l.f.Store.DB().ExecContext(t.Context(), l.f.Store.Rebind("UPDATE messages SET source_message_id = 'moved' WHERE id = ?"), id)
	require.NoError(t, err)
}

func (l *filingFixture) nextQuestion() int64 {
	return l.f.PersistEmail(storetest.EmailSpec{Thread: "owed", From: "alex@example.test", To: []string{storetest.OwnerAddress}, Body: "Who signs?", SentAt: time.Now().UTC().Add(-48 * time.Hour)})
}

func (l *filingFixture) finishFirst(t *testing.T) int64 {
	t.Helper()
	id := l.nextQuestion()
	w := l.do(t, "POST", fmt.Sprintf("/api/v1/loops/%d/done?question_message_ids=%d", l.owed, l.owed), "")
	require.Equal(t, 200, w.Code, w.Body.String())
	return id
}

func (l *filingFixture) hide(t *testing.T, id int64) {
	t.Helper()
	_, err := l.f.Store.DB().ExecContext(t.Context(), l.f.Store.Rebind("UPDATE messages SET deleted_at = CURRENT_TIMESTAMP WHERE id = ?"), id)
	require.NoError(t, err)
}

func TestFileLoopRepeat(t *testing.T) {
	for _, change := range []string{"close", "answer", "done", "save", "move", "dedup", "deleted"} {
		t.Run(change, func(t *testing.T) {
			l := newFilingFixture(t)
			first := l.file(t, l.owed, 200)
			id := l.owed
			switch change {
			case "move":
				l.move(t, id)
				issues, _, err := l.ops.Find(t.Context(), id, 0)
				require.NoError(t, err)
				require.Len(t, issues, 1)
				assert.Equal(t, first.Issue.UID, issues[0].UID)
				repeat := l.file(t, id, 200)
				assert.True(t, repeat.AlreadyFiled)
				assert.Equal(t, first.Issue, repeat.Issue)

				// A later archive row reusing the same ID needs a new issue.
				_, err = l.f.Store.DB().ExecContext(t.Context(), l.f.Store.Rebind("UPDATE messages SET archived_at = ? WHERE id = ?"), time.Now().UTC().Add(time.Hour), id)
				require.NoError(t, err)
				fresh := l.file(t, id, 200)
				assert.False(t, fresh.AlreadyFiled)
				assert.NotEqual(t, first.Issue.UID, fresh.Issue.UID)
				return
			case "deleted":
				l.endpoint.DeleteIssue(t, first.Issue.UID, first.Issue.QualifiedRef)
				w := l.do(t, "POST", fmt.Sprintf("/api/v1/loops/%d/kata-issue", l.owed), "")
				require.Equal(t, 409, w.Code, w.Body.String())
				assert.Contains(t, w.Body.String(), "Restore it in Kata")
				assert.NotContains(t, w.Body.String(), "new idempotency key")
				return
			case "close":
				l.endpoint.CloseIssue(t, first.Issue.UID)
				l.answer()
				repeat := l.file(t, id, 200)
				assert.True(t, repeat.AlreadyFiled)
				assert.Equal(t, first.Issue.UID, repeat.Issue.UID)
				assert.Equal(t, "closed", repeat.Issue.Status)
				return
			case "answer":
				l.finishFirst(t)
				l.answer()
			case "done":
				id = l.finishFirst(t)
			case "dedup":
				l.hide(t, id)
			case "save":
				l.savePerson(t, "alex@example.test")
			}
			l.checkRepeat(t, id, first.Issue.UID)
		})
	}
}

func (l *filingFixture) citeElsewhere(t *testing.T, id int64) string {
	t.Helper()
	evidence, err := l.ops.Prepare(t.Context(), []kataevidence.Selector{{Kind: "message", MessageID: id, MaxChars: new(10)}})
	require.NoError(t, err)
	created, err := l.ops.Create(t.Context(), "elsewhere", kataissues.CreateInput{Title: "Review", Evidence: []kataevidence.Reference{evidence[0].Reference}})
	require.NoError(t, err)
	return created.Issue.UID
}

func TestFileLoopOtherCitations(t *testing.T) {
	for _, cited := range []string{"same", "later", "done"} {
		t.Run(cited, func(t *testing.T) {
			l := newFilingFixture(t)
			id, requested := l.owed, l.owed
			switch cited {
			case "later":
				id = l.nextQuestion()
			case "done":
				requested = l.finishFirst(t)
			}
			uid := l.citeElsewhere(t, id)
			repeat := l.file(t, requested, 200)
			// Looking up the oldest question instead of the requested one
			// would pick up the done question's unrelated citation.
			if cited != "same" {
				assert.False(t, repeat.AlreadyFiled)
				assert.NotEqual(t, uid, repeat.Issue.UID)
				issues, _, err := l.ops.Find(t.Context(), requested, 0)
				require.NoError(t, err)
				require.Len(t, issues, 1)
				assert.Equal(t, repeat.Issue.UID, issues[0].UID)
				return
			}
			assert.True(t, repeat.AlreadyFiled)
			assert.Equal(t, uid, repeat.Issue.UID)
			l.checkIncomplete(t)
		})
	}
}

func (l *filingFixture) checkIncomplete(t *testing.T) {
	t.Helper()
	_, err := l.client.CreateTask(t.Context(), katatest.Project, "broken", taskclient.KataCreate{Title: "Unreadable", Metadata: map[string]any{kataissues.EvidenceMetadataKey: "unknown"}})
	require.NoError(t, err)
	out := l.file(t, l.list(t, "").Items[0].AnchorMessageID, 200)
	assert.True(t, out.CheckIncomplete)
	assert.False(t, out.AlreadyFiled)
}

func TestFileLoopUnavailable(t *testing.T) {
	off := newLoopFixture(t)
	off.file(t, off.owed, 503)
	l := newFilingFixture(t)
	l.file(t, "c0", 400)
	l.file(t, 999999, 404)
	l.answer()
	l.file(t, l.owed, 404)
	issues, _, err := l.ops.Open(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, issues)
	l.server.Close()
	l.file(t, l.list(t, "").Items[0].AnchorMessageID, 503)
	assert.Len(t, l.list(t, "").Items, 1)
}

func (l *filingFixture) checkRepeat(t *testing.T, loop any, uid string) {
	t.Helper()
	got := l.file(t, loop, 200)
	assert.True(t, got.AlreadyFiled)
	assert.Equal(t, uid, got.Issue.UID)
}

func TestFileLoopPromise(t *testing.T) {
	for _, first := range []string{"question", "promise", "elsewhere", "dedup"} {
		t.Run(first, func(t *testing.T) {
			l := newFilingFixture(t)
			const quote = "I'll send the draft."
			const body = "Hi. " + quote + " Can you review it?"
			id := l.f.PersistEmail(storetest.EmailSpec{Thread: "promise", From: storetest.OwnerAddress, To: []string{"alex@example.test"}, Body: body, SentAt: time.Now().UTC().Add(-5 * 24 * time.Hour)})
			require.NoError(t, l.f.Store.SaveCommitmentReads(t.Context(), []peoplesweep.CommitmentRead{{MessageID: id, BodySHA256: store.CommitmentBodyHash(body), Promises: []peoplesweep.CommitmentPromise{{Summary: "Send draft", Quote: quote, Start: 4, End: 4 + int64(len(quote))}}}}))
			key := fmt.Sprintf("c%d", id)
			if first == "promise" {
				path := "/api/v1/loops/commitments/" + key + "/decision"
				require.Equal(t, 200, l.do(t, "POST", path, `{"state":"done"}`).Code)
				l.file(t, key, 404)
				require.Equal(t, 200, l.do(t, "POST", path, `{"state":"open"}`).Code)
			}
			if first == "elsewhere" {
				uid := l.citeElsewhere(t, id)
				l.checkRepeat(t, key, uid)
				return
			}
			var question FileLoopResponse
			if first == "question" {
				question = l.file(t, id, 200)
			}
			out := l.file(t, key, 200)
			if first == "dedup" {
				l.hide(t, id)
				l.checkRepeat(t, key, out.Issue.UID)
				return
			}
			if first == "promise" {
				question = l.file(t, id, 200)
			}
			assert.False(t, question.AlreadyFiled)
			assert.False(t, out.AlreadyFiled)
			assert.NotEqual(t, question.Issue.UID, out.Issue.UID)
			l.move(t, id)
			l.checkRepeat(t, key, out.Issue.UID)
			l.checkRepeat(t, id, question.Issue.UID)
			assert.Equal(t, "Promised alex@example.test: "+quote, out.Issue.Title)
			task, err := l.client.GetTask(t.Context(), katatest.Project, out.Issue.Ref)
			require.NoError(t, err)
			assert.Contains(t, task.Body, quote)
			assert.NotContains(t, task.Body, "Hi.")
			assert.NotContains(t, task.Body, "Can you review it?")
		})
	}
}
