package cmd

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/cachebuild"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/query/analytics"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func TestArchiveRemoteImagesRequiresTrackingConsentBeforeDispatch(t *testing.T) {
	require := require.New(t)
	command := newArchiveRemoteImagesCmd()
	command.SetContext(testInvocationContext(t.Context(), config.NewDefaultConfig(), invocationOptions{}))
	require.ErrorContains(command.RunE(command, nil), "--allow-tracking")
	require.NoError(command.Flags().Set("allow-tracking", "true"))
	require.NoError(command.Flags().Set("limit", "-1"))
	require.ErrorContains(command.RunE(command, nil), "limit")
}

func TestArchiveRemoteImagesSourceID(t *testing.T) {
	cfg := lifecycleTestConfig(t.TempDir())
	ctx := withStoreResolverConfig(t, cfg)
	markDaemonCLISubprocessForTest(t)
	st := testutil.NewSQLiteTestStoreAt(t, cfg.DatabaseDSN())
	mail, _, err := testutil.CreateIndexedSourceMessage(ctx, st, "user@example.com", "first", "First", "")
	require.NoError(t, err)
	_, _, err = testutil.CreateIndexedSourceMessage(ctx, st, "other@example.com", "second", "Second", "")
	require.NoError(t, err)
	chat, err := st.GetOrCreateSource("slack", "workspace")
	require.NoError(t, err)
	conv, err := st.EnsureConversation(ctx, chat.ID, "thread", "Chat")
	require.NoError(t, err)
	_, err = st.PersistMessage(&store.MessagePersistData{
		Message: &store.Message{SourceID: chat.ID, SourceMessageID: "chat", ConversationID: conv, MessageType: "slack"},
	})
	require.NoError(t, err)
	require.NoError(t, st.Close())

	for _, tc := range []struct {
		id                  int64
		wantErr, wantOutput string
	}{
		{-1, "source ID and limit must not be negative", ""},
		{0, "", "Messages: 2\n"},
		{999, "source 999: source not found", ""},
		{chat.ID, "", fmt.Sprintf("Source %d has no email messages to scan.", chat.ID)},
		{mail.ID, "", "Messages: 1\n"},
	} {
		t.Run(strconv.FormatInt(tc.id, 10), func(t *testing.T) {
			var out bytes.Buffer
			command := newArchiveRemoteImagesCmd()
			command.SetOut(&out)
			command.SetErr(io.Discard)
			command.SetArgs([]string{"--allow-tracking", "--source-id", strconv.FormatInt(tc.id, 10)})
			err := command.ExecuteContext(ctx)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)
				assert.NotContains(t, out.String(), "Messages:")
				return
			}
			require.NoError(t, err)
			assert.Contains(t, out.String(), tc.wantOutput)
			if tc.id != chat.ID {
				assert.NotContains(t, out.String(), "has no email messages")
			}
		})
	}
}

func TestArchivedRemoteImagesThroughDaemonAdapter(t *testing.T) {
	assert, require := assert.New(t), require.New(t)
	assert.True(attachmentProducingCommand([]string{"archive-remote-images", "--allow-tracking"}))
	st := testutil.NewTestStore(t)
	configuration := config.NewDefaultConfig()
	configuration.Data.DataDir = t.TempDir()
	src, err := st.GetOrCreateSource("eml", "user@example.com")
	require.NoError(err)
	conv, err := st.EnsureConversation(t.Context(), src.ID, "remote-images", "Images")
	require.NoError(err)
	target := "https://images.example/chart.png"
	key := fmt.Sprintf("remote-image:%x", sha256.Sum256([]byte(target)))
	id, err := st.PersistMessage(&store.MessagePersistData{
		Message:  &store.Message{SourceID: src.ID, SourceMessageID: "remote-image", ConversationID: conv, MessageType: "email"},
		BodyHTML: sql.NullString{String: `<img src="` + target + `">`, Valid: true},
	})
	require.NoError(err)
	content := []byte("\x89PNG\r\n\x1a\nimage")
	receipt, err := export.StoreAttachmentFileDurable(t.Context(), configuration.AttachmentsDir(), &mime.Attachment{ContentType: "image/png", Content: content})
	require.NoError(err)
	require.NoError(st.UpsertAttachmentRecord(t.Context(), id, store.AttachmentWrite{
		Filename: "image.png", MIMEType: "image/png", StoragePath: receipt.StoragePath, ContentHash: receipt.ContentHash,
		Size: int64(len(content)), SourceAttachmentID: key, SourcePartKey: key, ContentID: key,
		Role: store.AttachmentRoleInline, RoleSource: store.AttachmentRoleSourceImporterSemantics,
	}))
	daemon := api.NewServerWithOptions(api.ServerOptions{Config: configuration, Store: &storeAPIAdapter{store: st}, Logger: slog.Default()})
	response := httptest.NewRecorder()
	daemon.Router().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("/api/v1/messages/%d", id), nil))
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	assert.Contains(response.Body.String(), "cid:"+key)
	response = httptest.NewRecorder()
	daemon.Router().ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("/api/v1/messages/%d/inline?cid=%s", id, key), nil))
	require.Equal(http.StatusOK, response.Code, response.Body.String())
	assert.Equal(content, response.Body.Bytes())
}

func TestConfiguredRemoteImageFetcherDefaultsOff(t *testing.T) {
	assert := assert.New(t)
	cfg := config.NewDefaultConfig()
	assert.Nil(configuredRemoteImageFetcher(cfg))
	cfg.Sync.ArchiveRemoteImages = true
	assert.NotNil(configuredRemoteImageFetcher(cfg))
	cfg.Sync.ArchiveRemoteImages = false
	assert.Nil(configuredRemoteImageFetcher(cfg))
}

func TestArchiveRemoteImagesRefreshesExistingCacheOnReuse(t *testing.T) {
	useRealCacheRebuild(t)
	assert, require := assert.New(t), require.New(t)
	configuration := lifecycleTestConfig(t.TempDir())
	testCtx := withStoreResolverConfig(t, configuration)
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))

	st := testutil.NewSQLiteTestStoreAt(t, configuration.DatabaseDSN())
	src, err := st.GetOrCreateSource("eml", "user@example.com")
	require.NoError(err)
	conv, err := st.EnsureConversation(t.Context(), src.ID, "remote-images", "Images")
	require.NoError(err)
	target := "https://images.example/chart.png"
	key := fmt.Sprintf("remote-image:%x", sha256.Sum256([]byte(target)))
	id, err := st.PersistMessage(&store.MessagePersistData{
		Message: &store.Message{
			SourceID: src.ID, SourceMessageID: "remote-image", ConversationID: conv, MessageType: "email",
			SentAt: sql.NullTime{Time: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC), Valid: true},
		},
		BodyHTML: sql.NullString{String: `<img src="` + target + `">`, Valid: true},
	})
	require.NoError(err)
	require.NoError(st.Close())
	_, err = cachebuild.Build(t.Context(), configuration.DatabaseDSN(), configuration.AnalyticsDir(), true)
	require.NoError(err)

	// Model an interrupted backfill: bytes and rows exist, but the cache
	// still represents the message before remote images were archived.
	st, err = store.Open(configuration.DatabaseDSN())
	require.NoError(err)
	content := []byte("\x89PNG\r\n\x1a\nimage")
	receipt, err := export.StoreAttachmentFileDurable(t.Context(), configuration.AttachmentsDir(), &mime.Attachment{ContentType: "image/png", Content: content})
	require.NoError(err)
	require.NoError(st.UpsertRemoteImageAttachment(testCtx, id, store.AttachmentWrite{
		Filename: "image.png", MIMEType: "image/png", StoragePath: receipt.StoragePath, ContentHash: receipt.ContentHash,
		Size: int64(len(content)), SourceAttachmentID: key, SourcePartKey: key, ContentID: key,
		Role: store.AttachmentRoleInline, RoleSource: store.AttachmentRoleSourceImporterSemantics,
	}))
	require.NoError(st.Close())

	command := newArchiveRemoteImagesCmd()
	command.SetContext(testCtx)
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--allow-tracking"})
	require.NotNil(invocationFromCommand(command))
	require.Same(configuration, invocationFromCommand(command).cfg)
	require.NoError(command.ExecuteContext(testCtx))

	engine, err := analytics.Open(t.Context(), configuration.AnalyticsDir(), "", nil)
	require.NoError(err)
	result, queryErr := engine.QuerySQL(testCtx, `
		SELECT m.attachment_count, m.has_attachments, COUNT(a.attachment_id)
		FROM messages m LEFT JOIN attachments a ON a.message_id = m.id
		GROUP BY m.id, m.attachment_count, m.has_attachments`)
	require.NoError(engine.Close())
	require.NoError(queryErr)
	require.Len(result.Rows, 1)
	assert.Equal("1", fmt.Sprint(result.Rows[0][0]), "cached attachment count")
	assert.Equal(true, result.Rows[0][1], "cached attachment filter flag")
	assert.Equal("1", fmt.Sprint(result.Rows[0][2]), "cached Files entry")
}
