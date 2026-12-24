package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/attachmentstore"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/importer"
	"go.kenn.io/msgvault/internal/opserr"
	"go.kenn.io/msgvault/internal/query"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
	"go.kenn.io/msgvault/internal/testutil/email"
)

func TestArchiveAttachmentEvidence(t *testing.T) {
	testutil.SkipIfPostgres(t, "SQLite archive fixture")
	const (
		earlier   = "Ship on Monday."
		current   = "Ship on Friday."
		finalFile = "North: Friday"
	)
	var mailbox bytes.Buffer
	for i, m := range []struct{ id, subject, body, file string }{
		{"north", "North", earlier, "North: Monday"},
		{"copy", "Re: North", "Resending the plan.", "North: Monday"},
		{"final", "Re: North", current + "\n\n> " + earlier, finalFile},
		{"south", "South", "Separate project.", "South: Sunday"},
	} {
		msg := email.NewMessage().From("alice@example.com").To("bob@example.com").
			Date(fmt.Sprintf("Mon, 01 Jan 2024 %02d:00:00 +0000", 12+i)).
			Header("Message-ID", "<"+m.id+"@example.com>").
			Subject(m.subject).Body(m.body+"\n").
			WithAttachment("plan.txt", "text/plain", []byte(m.file))
		if m.subject == "Re: North" {
			msg.Header("In-Reply-To", "<north@example.com>").Header("References", "<north@example.com>")
		}
		fmt.Fprintf(&mailbox, "From alice@example.com Mon Jan 1 %02d:00:00 2024\n", 12+i)
		mailbox.Write(msg.Bytes())
		mailbox.WriteByte('\n')
	}
	path := filepath.Join(t.TempDir(), "mail.mbox")
	require.NoError(t, os.WriteFile(path, mailbox.Bytes(), 0600))

	type message struct {
		ID             int64  `json:"id"`
		Body           string `json:"body_text"`
		HasAttachments bool   `json:"has_attachments"`
		Attachments    []struct {
			Filename string `json:"filename"`
			Hash     string `json:"content_hash"`
		} `json:"attachments"`
	}
	root := t.TempDir()
	cfg := &config.Config{HomeDir: root, Data: config.DataConfig{DataDir: root}}
	st := testutil.NewSQLiteTestStoreAt(t, filepath.Join(root, "msgvault.db"))
	summary, err := importer.ImportMbox(t.Context(), st, path, importer.MboxImportOptions{
		SourceType: "mbox", Identifier: "bob@example.com", NoResume: true, AttachmentsDir: cfg.AttachmentsDir(),
	})
	require.NoError(t, err)
	require.Equal(t, int64(4), summary.MessagesAdded)
	ctx := archiveEvidenceCLI(t, st, cfg)
	run := func(template *cobra.Command, args ...string) []byte {
		t.Helper()
		out, err := runEvidenceCommand(ctx, t, template, args...)
		require.NoError(t, err, "%s %v", template.Name(), args)
		return out
	}
	type hit struct {
		ID             int64  `json:"id"`
		Subject        string `json:"subject"`
		ConversationID int64  `json:"conversation_id"`
	}
	var hits []hit
	for _, offset := range []string{"0", "2"} {
		var rows []hit
		require.NoError(t, json.Unmarshal(run(searchCmd, "filename:plan.txt", "--limit", "2", "--offset", offset, "--json"), &rows))
		require.Len(t, rows, 2)
		hits = append(hits, rows...)
	}
	// The newest filename match belongs to a different conversation.
	require.Equal(t, "South", hits[0].Subject)
	require.Equal(t, "Re: North", hits[1].Subject)
	target := hits[1]
	require.NotEqual(t, hits[0].ConversationID, target.ConversationID)
	id := strconv.FormatInt(target.ID, 10)
	var thread []message
	for _, offset := range []int{0, 2} {
		var page struct {
			ConversationID int64     `json:"conversation_id"`
			Offset         int       `json:"offset"`
			Total          int       `json:"total"`
			HasMore        bool      `json:"has_more"`
			Messages       []message `json:"messages"`
		}
		require.NoError(t, json.Unmarshal(run(newShowThreadCmd(), id, "--limit", "2", "--offset", strconv.Itoa(offset), "--json"), &page))
		require.Equal(t, target.ConversationID, page.ConversationID)
		assert.Equal(t, 3, page.Total)
		assert.Equal(t, offset, page.Offset)
		assert.Equal(t, offset == 0, page.HasMore)
		require.Len(t, page.Messages, min(2, 3-offset))
		thread = append(thread, page.Messages...)
	}
	assert.Contains(t, thread[0].Body, earlier)
	assert.Contains(t, thread[2].Body, current)
	assert.NotContains(t, thread[2].Body, earlier)
	var detail message
	require.NoError(t, json.Unmarshal(run(showMessageCmd, id, "--json"), &detail))
	require.Equal(t, target.ID, detail.ID)
	assert.Contains(t, detail.Body, "> "+earlier)
	assert.Equal(t, detail.Attachments, thread[2].Attachments)

	files := make(map[string]bool)
	for i, msg := range thread {
		require.Equal(t, hits[3-i].ID, msg.ID)
		require.Len(t, msg.Attachments, 1)
		att := msg.Attachments[0]
		assert.Equal(t, "plan.txt", att.Filename)
		require.NotEmpty(t, att.Hash)
		files[att.Hash] = true
	}
	assert.Len(t, files, 2)
	assert.Equal(t, thread[0].Attachments[0].Hash, thread[1].Attachments[0].Hash)
	require.Len(t, detail.Attachments, 1)
	hash := detail.Attachments[0].Hash
	require.Equal(t, fmt.Sprintf("%x", sha256.Sum256([]byte(finalFile))), hash)
	assert.Equal(t, []byte(finalFile), run(exportAttachmentCmd, hash, "-o", "-"))

	// Leave only metadata for the requested file. Other plan.txt files are
	// still available, but neither they nor a catalog hash prove its bytes.
	file, err := export.StoragePath(cfg.AttachmentsDir(), hash)
	require.NoError(t, err)
	require.NoError(t, os.Remove(file))
	_, err = st.DB().ExecContext(t.Context(), "DELETE FROM message_raw WHERE message_id = ?", target.ID)
	require.NoError(t, err)
	_, err = st.GetMessageRawContext(t.Context(), target.ID)
	require.ErrorIs(t, err, sql.ErrNoRows)

	var metadata message
	require.NoError(t, json.Unmarshal(run(showMessageCmd, id, "--json"), &metadata))
	require.True(t, metadata.HasAttachments)
	require.Equal(t, detail.Attachments, metadata.Attachments)
	// Report unavailable bytes and stop instead of substituting a same-name file.
	out, err := runEvidenceCommand(ctx, t, exportAttachmentCmd, metadata.Attachments[0].Hash, "-o", "-")
	require.Error(t, err)
	assert.Equal(t, opserr.KindNotFound, opserr.KindOf(err))
	assert.Empty(t, out)
}

func archiveEvidenceCLI(t *testing.T, st *store.Store, cfg *config.Config) context.Context {
	t.Helper()
	blobs, err := attachmentstore.New(store.NewPackCatalog(st), cfg.AttachmentsDir())
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, blobs.Close()) })
	logger := testDiscardLogger()
	srv := api.NewServerWithOptions(api.ServerOptions{
		Config: cfg, Logger: logger, BlobStore: blobs,
		Store:  &storeAPIAdapter{store: st, config: cfg, logger: logger},
		Engine: query.NewSQLiteEngine(st.DB()),
	})
	t.Cleanup(func() { assert.NoError(t, srv.Shutdown(context.WithoutCancel(t.Context()))) })
	server := httptest.NewTestServer(t, srv.Router())
	server.Start() // The CLI creates its own HTTP client and needs a loopback URL.
	ctx := configureRemoteDaemonForTest(t, server.URL)
	resetSearchFlags()
	t.Cleanup(resetSearchFlags)
	oldJSON, oldOutput := showMessageJSON, exportAttachmentOutput
	t.Cleanup(func() { showMessageJSON, exportAttachmentOutput = oldJSON, oldOutput })
	return ctx
}

func runEvidenceCommand(ctx context.Context, t *testing.T, template *cobra.Command, args ...string) ([]byte, error) {
	t.Helper()
	cmd := cloneCommandDefinition(template, template.Name())
	var out, stderr bytes.Buffer
	cmd.SilenceUsage = true
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs(args)
	done := captureStdout(t)
	err := cmd.ExecuteContext(ctx)
	out.WriteString(done())
	return out.Bytes(), err
}
