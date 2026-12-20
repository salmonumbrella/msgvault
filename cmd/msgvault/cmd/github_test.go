package cmd

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/fileutil"
	"go.kenn.io/msgvault/internal/messageimport"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestGitHubSyncEmptyTokenPrintsSummary(t *testing.T) {
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	t.Setenv(config.DefaultGitHubTokenEnv, "")
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	cfg.Analytics.AutoBuildCache = false
	cmd := newSyncGitHubCmd()
	cmd.SetContext(testInvocationContext(t.Context(), cfg, invocationOptions{}))
	var output bytes.Buffer
	cmd.SetOut(&output)
	cmd.SetErr(&output)
	require.Error(t, cmd.Execute())
	assert.Contains(t, output.String(), "Archived 0 new GitHub messages. Failed: 0; Skipped: 0.")
}

func TestGitHubSyncEarlyFailureDoesNotConfirmNumericIdentity(t *testing.T) {
	for _, mode := range []string{"scheduled", "manual"} {
		t.Run(mode, func(t *testing.T) {
			failEvents := true
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/user":
					assert.Equal(t, "Bearer synthetic", r.Header.Get("Authorization"))
					_, _ = io.WriteString(w, `{"id":123,"login":"Author"}`)
				case "/users/author/events":
					if failEvents {
						w.WriteHeader(http.StatusUnauthorized)
						return
					}
					_, _ = io.WriteString(w, `[]`)
				case "/graphql":
					_, _ = io.WriteString(w, `{"data":{"viewer":{}}}`)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(server.Close)
			serverURL, err := url.Parse(server.URL)
			require.NoError(t, err)
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			http.DefaultTransport = testTransport(func(r *http.Request) (*http.Response, error) {
				request := r.Clone(r.Context())
				request.URL.Scheme, request.URL.Host = serverURL.Scheme, serverURL.Host
				return original.RoundTrip(request)
			})
			t.Setenv(config.DefaultGitHubTokenEnv, "")
			t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
			cfg := config.NewDefaultConfig()
			cfg.HomeDir = t.TempDir()
			cfg.Data.DataDir = cfg.HomeDir
			cfg.GitHub.TokenFile = filepath.Join(cfg.HomeDir, "github-token")
			require.NoError(t, fileutil.SecureWriteFile(cfg.GitHub.TokenFile, []byte("synthetic\n"), 0o600))
			cfg.Analytics.AutoBuildCache = false
			ctx := testInvocationContext(t.Context(), cfg, invocationOptions{})
			st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
			run := func() error {
				if mode == "scheduled" {
					return runConfiguredGitHubSync(ctx, st)
				}
				cmd := newSyncGitHubCmd()
				cmd.SetOut(io.Discard)
				cmd.SetErr(io.Discard)
				return cmd.ExecuteContext(ctx)
			}
			require.Error(t, run())
			sources, err := st.ListSourcesContext(t.Context(), "github")
			require.NoError(t, err)
			require.Len(t, sources, 1)
			identities, err := st.ListAccountIdentitiesContext(t.Context(), sources[0].ID)
			require.NoError(t, err)
			assert.Empty(t, identities)
			failEvents = false
			require.NoError(t, run())
			identities, err = st.ListAccountIdentitiesContext(t.Context(), sources[0].ID)
			require.NoError(t, err)
			require.Len(t, identities, 1)
			assert.Equal(t, "author", identities[0].Address)
		})
	}
}

func TestGitHubReplyTarget(t *testing.T) {
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	t.Setenv(config.DefaultGitHubTokenEnv, "")
	cfg := config.NewDefaultConfig()
	cfg.HomeDir = t.TempDir()
	cfg.Data.DataDir = cfg.HomeDir
	ctx := testInvocationContext(t.Context(), cfg, invocationOptions{})
	st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
	archive := func(platform, account string) string {
		t.Helper()
		source, err := st.GetOrCreateSourceContext(ctx, platform, account)
		require.NoError(t, err)
		writer := messageimport.NewWriter(st, source, messageimport.WithSenderIdentifierType("github"))
		write, err := writer.Write(ctx, messageimport.ImportedMessage{
			ExternalID: "comment:23", MessageType: "github_comment",
			Conversation: messageimport.MessageImportConversation{ExternalID: "123#8", Title: "Example"},
			Sender:       messageimport.MessageImportSender{Name: "Author", ID: "author"},
			SentAt:       "2026-01-01T00:00:00Z", BodyMarkdown: "Timeline",
			Metadata: map[string]any{"github": map[string]any{"id": 23, "event": "commented"}},
		})
		require.NoError(t, err)
		return strconv.FormatInt(write.MessageID, 10)
	}
	var out, stderr bytes.Buffer
	run := func(id string) error {
		out.Reset()
		stderr.Reset()
		cmd := newGitHubReplyTargetCmd()
		cmd.SetArgs([]string{id})
		cmd.SetOut(&out)
		cmd.SetErr(&stderr)
		return cmd.ExecuteContext(ctx)
	}
	require.NoError(t, run(archive("github", "1")))
	assert.Equal(t, "Archived account ID: 1\nRepository ID: 123\nIssue or PR number: 8\nSelected message: comment:23\nDestination: top-level timeline comment\n", out.String())
	assert.Empty(t, stderr.String())
	for _, id := range []string{"0", "comment:23", archive("github", "login"), archive("messages", "2")} {
		require.Error(t, run(id))
		assert.Empty(t, out.String())
		assert.NotEmpty(t, stderr.String())
		assert.NotContains(t, stderr.String(), "Usage:")
	}
}
