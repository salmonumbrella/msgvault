package cmd

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestChatListCommandPagesAndOpensChatsThroughProductionAdapter(t *testing.T) {
	requirements := require.New(t)
	assertions := assert.New(t)
	testutil.SkipIfPostgres(t, "the text routes need the SQLite query engine")
	st := testutil.NewTestStore(t)
	day := func(n int) time.Time { return time.Date(2026, 3, n, 12, 0, 0, 0, time.UTC) }
	addConversation := func(sourceType, kind, title string, sent []time.Time, texts []string) int64 {
		source, err := st.GetOrCreateSource(sourceType, sourceType+"-account")
		requirements.NoError(err)
		conversation, err := st.EnsureConversationWithType(source.ID, title, kind, title)
		requirements.NoError(err)
		messageType := sourceType
		if sourceType == "gmail" {
			messageType = "email"
		}
		for i, text := range texts {
			id, err := st.UpsertMessage(&store.Message{
				SourceID: source.ID, SourceMessageID: title + strconv.Itoa(i), ConversationID: conversation,
				MessageType: messageType, SentAt: sql.NullTime{Time: sent[i], Valid: true},
				Snippet: sql.NullString{String: text, Valid: true},
			})
			requirements.NoError(err)
			requirements.NoError(st.UpsertMessageBody(id, sql.NullString{String: text, Valid: true}, sql.NullString{}))
		}
		return conversation
	}
	oldest := addConversation("imessage", "direct_chat", "Oldest chat",
		[]time.Time{day(1), day(2), day(3)}, []string{"first of oldest", "second of oldest", "third of oldest"})
	middle := addConversation("whatsapp", "group_chat", "Lunch\x1b[31m plans\tand\nmore",
		[]time.Time{day(4)}, []string{"see\x1b[2J you\tat\nseven"})
	newest := addConversation("whatsapp", "direct_chat", "Newest chat",
		[]time.Time{day(5)}, []string{"hello from newest"})
	email := addConversation("gmail", "email_thread", "Email thread",
		[]time.Time{day(6)}, []string{"mail body"})

	server := api.NewServerWithOptions(api.ServerOptions{
		Config:        &config.Config{Server: config.ServerConfig{APIKey: "fixture-key"}},
		Store:         &storeAPIAdapter{store: st},
		Engine:        query.NewSQLiteEngine(st.DB()),
		Logger:        slog.New(slog.DiscardHandler),
		OperationGate: api.NewSerialOperationGate(),
	})
	httpServer := httptest.NewServer(server.Router())
	t.Cleanup(httpServer.Close)
	ctx := withStoreResolverConfig(t, &config.Config{Remote: config.RemoteConfig{
		URL: httpServer.URL, APIKey: "fixture-key", AllowInsecure: true,
	}})
	run := func(command *cobra.Command, args ...string) (string, string, error) {
		var stdout, stderr bytes.Buffer
		command.SetOut(&stdout)
		command.SetErr(&stderr)
		command.SetContext(ctx)
		command.SetArgs(args)
		err := command.Execute()
		return stdout.String(), stderr.String(), err
	}

	stdout, stderr, err := run(newChatListCommand(), "--limit", "2", "--json")
	requirements.NoError(err)
	assertions.Equal("More chats: use --offset 2\n", stderr)
	var page map[string]any
	requirements.NoError(json.Unmarshal([]byte(stdout), &page))
	assertions.NotContains(page, "total")
	assertions.InDelta(2, page["returned"], 0)
	assertions.InDelta(0, page["offset"], 0)
	assertions.Equal(true, page["has_more"])
	var typed chatListPage
	requirements.NoError(json.Unmarshal([]byte(stdout), &typed))
	requirements.Len(typed.Data, 2)
	assertions.Equal(chatListRow{
		ConversationID: newest, Title: "Newest chat", SourceType: "whatsapp",
		MessageCount: 1, ParticipantCount: 1, LastMessageAt: day(5), LastPreview: "hello from newest",
	}, typed.Data[0])
	assertions.Equal(middle, typed.Data[1].ConversationID)

	stdout, stderr, err = run(newChatListCommand(), "--offset", "2")
	requirements.NoError(err)
	assertions.Empty(stderr)
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	requirements.Len(lines, 3, stdout)
	assertions.Equal([]string{"ID", "LAST", "MESSAGE", "CHAT", "PREVIEW", "SOURCE", "MESSAGES"}, strings.Fields(lines[0]))
	assertions.Equal([]string{
		strconv.FormatInt(oldest, 10), "2026-03-03", "12:00:00Z", "Oldest", "chat",
		"third", "of", "oldest", "imessage", "3",
	}, strings.Fields(lines[2]))

	stdout, _, err = run(newChatListCommand())
	requirements.NoError(err)
	assertions.NotContains(stdout, "\x1b")
	assertions.NotContains(stdout, "\t")
	assertions.NotContains(stdout, "Email thread")
	lines = strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	requirements.Len(lines, 5, stdout)
	assertions.Contains(lines[3], "Lunch plans and more")
	assertions.Contains(lines[3], "see you at seven")

	stdout, stderr, err = run(newChatListCommand(), "--offset", "3", "--json")
	requirements.NoError(err)
	assertions.Empty(stderr)
	assertions.JSONEq(`{"data":[],"returned":0,"offset":3,"has_more":false}`, stdout)
	stdout, _, err = run(newChatListCommand(), "--offset", "3")
	requirements.NoError(err)
	assertions.Equal("No chats found.\n", stdout)

	stdout, _, err = run(newShowThreadCmd(), "--conversation", strconv.FormatInt(oldest, 10), "--offset", "1")
	requirements.NoError(err)
	assertions.Contains(stdout, "(3 messages, offset 1)")
	assertions.NotContains(stdout, "first of oldest")
	assertions.Contains(stdout, "second of oldest")
	assertions.Contains(stdout, "third of oldest")
	assertions.NotContains(stdout, "newest")
	assertions.NotContains(stdout, "mail body")

	_, _, err = run(newShowThreadCmd(), "--conversation", strconv.FormatInt(email, 10))
	requirements.ErrorContains(err, "no such chat")
}

func TestChatListCommandRejectsBadInputBeforeOpeningDaemon(t *testing.T) {
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(server.Close)
	ctx := withStoreResolverConfig(t, &config.Config{Remote: config.RemoteConfig{
		URL: server.URL, AllowInsecure: true,
	}})
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "501"}, {"--offset", "-1"}} {
		command := newChatListCommand()
		command.SetOut(io.Discard)
		command.SetErr(io.Discard)
		command.SetContext(ctx)
		command.SetArgs(args)
		err := command.Execute()
		require.ErrorContains(t, err, args[0]+" must be")
		assert.Equal(t, 2, ExitCode(err))
	}
	assert.Zero(t, requests.Load(), "invalid input must fail before any daemon request")
}
