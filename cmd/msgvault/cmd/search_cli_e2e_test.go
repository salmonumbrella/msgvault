//go:build sqlite_vec

package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/evalcmd/evaltest"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/storetest"
	"go.kenn.io/msgvault/internal/vector"
	"go.kenn.io/msgvault/internal/vector/hybrid"
	"go.kenn.io/msgvault/internal/vector/sqlitevec"
)

func builtCLIBinary(t *testing.T) string {
	t.Helper()
	binary := os.Getenv("MSGVAULT_E2E_BINARY")
	if binary == "" {
		t.Skip("set MSGVAULT_E2E_BINARY to the make build binary for end-to-end CLI verification")
	}
	binary, err := filepath.Abs(binary)
	require.NoError(t, err)
	return binary
}

func newBuiltCLIClient(t *testing.T, binary, root string, server *api.Server) (string, func(...string) string) {
	t.Helper()
	require := require.New(t)
	httpServer := httptest.NewServer(server.Router())
	t.Cleanup(httpServer.Close)
	// Cleanup runs after t.Context() is canceled.
	t.Cleanup(func() { require.NoError(server.Shutdown(context.WithoutCancel(t.Context()))) })
	home := filepath.Join(root, "cli-home")
	require.NoError(os.MkdirAll(home, 0700))
	require.NoError(os.WriteFile(filepath.Join(home, "config.toml"), []byte("[remote]\nurl = "+strconv.Quote(httpServer.URL)+"\nallow_insecure = true\n"), 0600))
	run := func(args ...string) string {
		t.Helper()
		command := exec.CommandContext(t.Context(), binary, append([]string{"--home", home}, args...)...)
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + root, "NO_COLOR=1"}
		var out, stderr bytes.Buffer
		command.Stdout = &out
		command.Stderr = &stderr
		require.NoError(command.Run(), "CLI %v: %s", args, stderr.String())
		return out.String()
	}
	return home, run
}

// Only the external embedding provider is substituted; the built CLI uses production retrieval and HTTP.
func TestSearchDiscoverabilityBuiltCLI(t *testing.T) {
	require := require.New(t)
	assert := assert.New(t)

	binary := builtCLIBinary(t)
	root := t.TempDir()
	dbPath := filepath.Join(root, "msgvault.db")
	st := testutil.NewSQLiteTestStoreAt(t, dbPath)
	source, err := st.GetOrCreateSource("gmail", "archive@example.com")
	require.NoError(err)
	conv, err := st.EnsureConversation(t.Context(), source.ID, "synthetic-thread", "Project plan")
	require.NoError(err)
	var ids []int64
	for i, fixture := range []struct {
		year     int
		filename string
	}{{2024, "plan.pdf"}, {2026, "plan.pdf"}, {2025, "notes.txt"}} {
		id := storetest.NewMessage(source.ID, conv).WithSourceMessageID(fmt.Sprintf("synthetic-%d", i)).WithSubject("Project plan").WithSnippet("stored preview").WithSentAt(time.Date(fixture.year, 1, 1, 0, 0, 0, 0, time.UTC)).Create(t, st)
		body := fmt.Sprintf("Reply %d contextneedle", i)
		require.NoError(st.UpsertMessageBody(id, sql.NullString{String: body, Valid: true}, sql.NullString{}))
		require.NoError(st.UpsertFTS(id, "Project plan", body, "sender@example.com", "recipient@example.com", ""))
		_, err = st.DB().ExecContext(t.Context(), `INSERT INTO attachments(message_id,filename,mime_type,size,storage_path) VALUES (?,?,'application/octet-stream',10,'synthetic')`, id, fixture.filename)
		require.NoError(err)
		ids = append(ids, id)
	}
	alex, err := st.EnsureParticipant("alex@example.com", "Alex Kim", "example.com")
	require.NoError(err)
	bob, err := st.EnsureParticipant("jimbob@example.com", "Jim Bob", "example.com")
	require.NoError(err)
	for i, sender := range []int64{alex, alex, bob} {
		require.NoError(st.ReplaceMessageRecipients(ids[i], "from", []int64{sender}, nil))
	}
	backend, err := sqlitevec.Open(t.Context(), sqlitevec.Options{Path: filepath.Join(root, "vectors.db"), MainPath: dbPath, MainDB: st.DB(), Dimension: 4})
	require.NoError(err)
	t.Cleanup(func() { require.NoError(backend.Close()) })
	vectorCfg := vector.Config{}
	fingerprint := vectorCfg.GenerationFingerprint()
	gen, err := backend.CreateGeneration(t.Context(), "synthetic", 4, fingerprint)
	require.NoError(err)
	require.NoError(backend.Upsert(t.Context(), gen, []vector.Chunk{
		{MessageID: ids[0], Vector: []float32{0.8, 0.6, 0, 0}},
		{MessageID: ids[1], Vector: []float32{0.6, 0.8, 0, 0}},
		{MessageID: ids[2], Vector: []float32{1, 0, 0, 0}},
	}))
	require.NoError(backend.ActivateGeneration(t.Context(), gen, true))
	engine := hybrid.NewEngine(backend, st.DB(), evaltest.Embedder{}, hybrid.Config{ExpectedFingerprint: fingerprint, RRFK: 60, KPerSignal: 10, SubjectBoost: 1})
	cfg := &config.Config{HomeDir: root}
	cfg.Data.DataDir = root
	server := api.NewServerWithOptions(api.ServerOptions{Config: cfg, Store: &storeAPIAdapter{store: st, config: cfg, logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}, Engine: query.NewSQLiteEngine(st.DB()), Logger: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))})
	server.SetVectorFeatures(engine, nil, backend, vectorCfg)
	home, run := newBuiltCLIClient(t, binary, root, server)
	decode := func(raw string, value any) {
		decoder := json.NewDecoder(strings.NewReader(raw))
		decoder.UseNumber()
		require.NoError(decoder.Decode(value))
	}
	var senderRows []query.MessageSummary
	decode(run("search", "from:alex", "--json"), &senderRows)
	var got []int64
	for _, row := range senderRows {
		got = append(got, row.ID)
	}
	assert.ElementsMatch([]int64{ids[0], ids[1]}, got)
	var semantic struct {
		Results []query.MessageSummary `json:"results"`
	}
	decode(run("search", "project from:alex", "--mode", "hybrid", "--json"), &semantic)
	require.Len(semantic.Results, 2)
	for _, row := range semantic.Results {
		assert.NotEqual(ids[2], row.ID)
	}

	command := exec.CommandContext(t.Context(), binary, "--home", home, "search", "from:@a.example OR from:@b.example", "--json")
	command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + root, "NO_COLOR=1"}
	var jsonOut, warningOut bytes.Buffer
	command.Stdout, command.Stderr = &jsonOut, &warningOut
	require.NoError(command.Run())
	var warningResults []map[string]any
	decode(jsonOut.String(), &warningResults)
	assert.Contains(warningOut.String(), `OR was matched as a literal word`)
	// The stored preview lacks this term, so this proves --snippet reaches the daemon's include_snippet path.
	out := run("search", "contextneedle", "--snippet")
	assert.Contains(out, "contextneedle")
	out = run("search", "contextneedle | missingterm", "--snippet")
	assert.Contains(out, "contextneedle")
	// These searches cover filename and metadata propagation across the CLI, daemon and retrieval adapters.
	out = run("search", "filename:plan.pdf", "--json")
	var fts []map[string]any
	decode(out, &fts)
	require.Len(fts, 2)
	for _, result := range fts {
		assert.NotEqual(json.Number(strconv.FormatInt(ids[2], 10)), result["id"], "exclude the message whose attachment does not match")
	}
	assert.Equal([]any{"plan.pdf"}, fts[0]["attachment_names"])
	// Isolated command roots don't prove the packaged alias and thread command can read through the daemon.
	out = run("show", strconv.FormatInt(ids[0], 10), "--body-only")
	assert.Contains(out, "Reply 0")
	out = run("show-thread", strconv.FormatInt(ids[0], 10))
	assert.Contains(out, "Reply 0")
	// The full pipeline must preserve relevance unless the user requests another sort.
	out = run("search", "project plan", "--mode", "vector", "--json")
	var ranked struct {
		Results []map[string]any `json:"results"`
	}
	decode(out, &ranked)
	require.Len(ranked.Results, 3)
	assert.Equal(json.Number(strconv.FormatInt(ids[2], 10)), ranked.Results[0]["id"], "the filename decoy ranks first without filtering")
	for _, mode := range []string{"vector", "hybrid"} {
		out = run("search", "project plan filename:plan.pdf", "--mode", mode, "--json")
		var semantic struct {
			Results []map[string]any `json:"results"`
		}
		decode(out, &semantic)
		require.Len(semantic.Results, 2)
		for _, result := range semantic.Results {
			assert.NotEqual(json.Number(strconv.FormatInt(ids[2], 10)), result["id"], "%s excludes the message whose attachment does not match", mode)
		}
		assert.Equal(json.Number(strconv.FormatInt(conv, 10)), semantic.Results[0]["conversation_id"])
		assert.Equal([]any{"plan.pdf"}, semantic.Results[0]["attachment_names"])
		// This boundary check proves after: reaches retrieval before ranking.
		out = run("search", "project plan after:2026-01-01", "--mode", mode, "--json")
		decode(out, &semantic)
		require.Len(semantic.Results, 1)
		assert.Equal(json.Number(strconv.FormatInt(ids[1], 10)), semantic.Results[0]["id"])
	}
	// The built command must put continuation advice after its results.
	for i := range 51 {
		address := fmt.Sprintf("sender-%02d@example.com", i)
		sender, err := st.EnsureParticipant(address, "", "example.com")
		require.NoError(err)
		message := storetest.NewMessage(source.ID, conv).WithSubject("overflowboundary").Build()
		message.SenderID = sql.NullInt64{Int64: sender, Valid: true}
		id, err := st.UpsertMessage(message)
		require.NoError(err)
		require.NoError(st.ReplaceMessageRecipients(id, "from", []int64{sender}, nil))
		require.NoError(st.UpsertFTS(id, "overflowboundary", "", address, "", ""))
	}
	for _, args := range [][]string{
		{"search", "overflowboundary"},
		{"list-senders"},
	} {
		command := exec.CommandContext(t.Context(), binary, append([]string{"--home", home}, args...)...)
		command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + root, "NO_COLOR=1"}
		combined, err := command.CombinedOutput()
		require.NoError(err, string(combined))
		footer := bytes.Index(combined, []byte("Showing 50 results"))
		require.GreaterOrEqual(footer, 0)
		assert.Greater(bytes.Index(combined, []byte("Hint:")), footer, "the hint follows the results footer")
	}
	// Follow the advice through both server limits using real retrieval.
	invoiceGeneration, err := backend.CreateGeneration(t.Context(), "synthetic", 4, fingerprint)
	require.NoError(err)
	var invoiceIDs []int64
	var invoiceChunks []vector.Chunk
	for i := range 312 {
		id := storetest.NewMessage(source.ID, conv).WithSourceMessageID(fmt.Sprintf("invoice-%d", i)).WithSubject("invoice").Create(t, st)
		require.NoError(st.UpsertFTS(id, "invoice", "invoice", "sender@example.com", "", ""))
		invoiceIDs = append(invoiceIDs, id)
		invoiceChunks = append(invoiceChunks, vector.Chunk{MessageID: id, Vector: []float32{1, float32(312-i) / 100, 0, 0}})
	}
	require.NoError(backend.Upsert(t.Context(), invoiceGeneration, invoiceChunks))
	require.NoError(backend.ActivateGeneration(t.Context(), invoiceGeneration, true))
	for _, step := range []struct {
		name                 string
		k, cap, limit, count int
		code, message        string
	}{
		{"more", 100, 313, 50, 50, "more_available", "more messages match; raise --limit"},
		{"both_caps", 100, 200, 200, 200, "ranking_limit_reached", "max_page_size_hybrid above 200 and vector.search.k_per_signal above 100"},
		{"candidate_cap", 100, 313, 312, 200, "candidate_limit_reached", "more messages match; raise vector.search.k_per_signal above 100 on the server and restart it, then raise --limit"},
		{"complete_union", 156, 313, 312, 312, "", ""},
	} {
		vectorCfg.Search.KPerSignal = step.k
		vectorCfg.Search.MaxPageSizeHybrid = new(step.cap)
		server.SetVectorFeatures(hybrid.NewEngine(backend, st.DB(), evaltest.Embedder{}, hybrid.Config{ExpectedFingerprint: fingerprint, RRFK: 60, KPerSignal: step.k, SubjectBoost: 1}), nil, backend, vectorCfg)
		for _, asJSON := range []bool{false, true} {
			args := []string{"--home", home, "--log-level=error", "search", "invoice", "--mode", "hybrid", "--limit", strconv.Itoa(step.limit)}
			if asJSON {
				args = append(args, "--json")
			}
			command := exec.CommandContext(t.Context(), binary, args...)
			command.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "USERPROFILE=" + home, "TMPDIR=" + root, "NO_COLOR=1"}
			var stdout, stderr bytes.Buffer
			command.Stdout, command.Stderr = &stdout, &stderr
			require.NoError(command.Run(), "%s: %s", step.name, stderr.String())
			if !asJSON {
				assert.Contains(stdout.String(), fmt.Sprintf("Showing %d results", step.count), step.name)
				assert.Equal(step.message != "", strings.Contains(stderr.String(), "Hint: "), step.name)
				assert.Contains(stderr.String(), step.message, step.name)
				continue
			}
			var page struct {
				Results []struct {
					ID int64 `json:"id"`
				} `json:"results"`
				Hints []struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"hints"`
			}
			require.NoError(json.Unmarshal(stdout.Bytes(), &page), step.name)
			require.Len(page.Results, step.count, step.name)
			assert.Empty(stderr.String(), step.name)
			if step.code == "" {
				assert.Empty(page.Hints)
				gotIDs := make([]int64, len(page.Results))
				for i, result := range page.Results {
					gotIDs[i] = result.ID
				}
				assert.ElementsMatch(invoiceIDs, gotIDs)
				continue
			}
			require.Len(page.Hints, 1, step.name)
			assert.Equal(step.code, page.Hints[0].Code)
			assert.Contains(page.Hints[0].Message, step.message)
		}
	}
}

func TestIMessageImportBuiltCLI(t *testing.T) {
	binary := builtCLIBinary(t)
	root := t.TempDir()
	setTestHome(t, root)
	t.Setenv("MSGVAULT_HOME", root)
	original := daemonCLIExecutableResolver
	daemonCLIExecutableResolver = func() (string, error) { return binary, nil }
	t.Cleanup(func() { daemonCLIExecutableResolver = original })

	cfg, err := config.Load("", root)
	require.NoError(t, err)
	st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
	logger := slog.New(slog.DiscardHandler)
	adapter := &storeAPIAdapter{store: st, config: cfg, options: invocationOptions{homeDir: root}, logger: logger}
	server := api.NewServerWithOptions(api.ServerOptions{Config: cfg, Store: adapter, Engine: query.NewSQLiteEngine(st.DB()), Logger: logger})
	_, run := newBuiltCLIClient(t, binary, root, server)

	chatPath, chat := testutil.NewIMessageAttachmentChatDB(t)
	messagesRoot := filepath.Dir(chatPath)
	seedAttachmentFile(t, filepath.Join(messagesRoot, "Attachments"), "voice.caf", "caffSYNTHETIC")

	// This live WAL fixture keeps both sidecars present throughout the test.
	// Establish SQLite's read mark for the final commit before hashing -shm.
	var want int
	require.NoError(t, chat.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM message").Scan(&want))
	require.Equal(t, 2, want)
	before := iMessageSourceHashes(t, messagesRoot)
	require.Contains(t, before, "chat.db-wal")
	require.Contains(t, before, "chat.db-shm")

	for pass := 1; pass <= 2; pass++ {
		run("import-imessage", "--db-path", chatPath, "--messages-root", messagesRoot, "--no-build-cache")
		assert.Equal(t, before, iMessageSourceHashes(t, messagesRoot), "source files after import %d", pass)
		var count int
		require.NoError(t, st.DB().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM messages").Scan(&count))
		assert.Equal(t, want, count, "archive count after import %d", pass)

		var stored, hashes int
		require.NoError(t, st.DB().QueryRowContext(t.Context(), `
			SELECT COUNT(*), COUNT(DISTINCT content_hash)
			FROM attachments WHERE attachment_state = 'stored'`).Scan(&stored, &hashes))
		assert.Equal(t, want, stored, "stored attachments after import %d", pass)
		assert.Equal(t, 1, hashes, "distinct attachment hashes after import %d", pass)

		var hits []struct {
			Snippet string `json:"snippet"`
		}
		require.NoError(t, json.Unmarshal([]byte(run("search", "Shared", "--json")), &hits))
		require.Len(t, hits, 1, "search after import %d", pass)
		assert.Equal(t, "Shared", hits[0].Snippet)
	}
}

func iMessageSourceHashes(t *testing.T, root string) map[string][sha256.Size]byte {
	t.Helper()
	hashes := make(map[string][sha256.Size]byte)
	source := os.DirFS(root)
	err := fs.WalkDir(source, ".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		file, err := source.Open(path)
		require.NoError(t, err)
		// Closing another descriptor for chat.db or -shm would release the
		// fixture connection's POSIX locks while the CLI is still using it.
		t.Cleanup(func() { assert.NoError(t, file.Close()) })
		data, err := io.ReadAll(file)
		require.NoError(t, err)
		hashes[path] = sha256.Sum256(data)
		return nil
	})
	require.NoError(t, err)
	return hashes
}
