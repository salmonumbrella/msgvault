package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	imap "github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/agentgrant"
	"go.kenn.io/msgvault/internal/api"
	"go.kenn.io/msgvault/internal/config"
	"go.kenn.io/msgvault/internal/gmail"
	imaplib "go.kenn.io/msgvault/internal/imap"
	"go.kenn.io/msgvault/internal/store"
	"go.kenn.io/msgvault/internal/testutil"
)

func draftTestFile(t *testing.T, a *storeAPIAdapter) string {
	t.Helper()
	root := t.TempDir()
	if a.config == nil {
		a.config = &config.Config{}
	}
	a.config.Data.DataDir = t.TempDir()
	a.config.Drafts.AttachmentRoots = []string{root}
	path := filepath.Join(root, "original,copy.pdf")
	require.NoError(t, os.WriteFile(path, []byte("approved"), 0600))
	return path
}

func TestDraftFileRoots(t *testing.T) {
	a := &storeAPIAdapter{}
	path := draftTestFile(t, a)
	root := filepath.Dir(path)
	outside := filepath.Join(t.TempDir(), "out")
	require.NoError(t, os.WriteFile(outside, []byte("outside"), 0600))
	link := filepath.Join(root, "link")
	require.NoError(t, os.Symlink(outside, link))
	for _, spec := range []string{"", "relative", root, outside, link, root + "/../out", path + ":", path + ":..", path + ":foo/bar", path + ":x:y", path + ":bad\nname", path + ":a\\b"} {
		file, err := parseDraftAttachment(spec, true, nil)
		if err == nil {
			_, err = a.draftFiles([]draftFileSpec{file})
		}
		require.Error(t, err, "%q", spec)
	}
	require.NoError(t, os.Truncate(path, draftAttachmentBudget))
	file, err := parseDraftAttachment(path, true, nil)
	require.NoError(t, err)
	files, err := a.draftFiles([]draftFileSpec{file})
	require.NoError(t, err)
	require.Len(t, files[0].Content, draftAttachmentBudget)
	_, err = a.draftFiles([]draftFileSpec{file, file})
	require.ErrorContains(t, err, "10 MiB")
	a.config.Drafts.AttachmentRoots = nil
	_, err = a.draftFiles([]draftFileSpec{file})
	require.Error(t, err)
}

func TestDraftFilesAuthorization(t *testing.T) {
	f := newDraftReplyFixture(t)
	a := f.grantedAdapter()
	missing := draftTestFile(t, a) + ".missing"
	req := api.CLIRunRequest{Args: []string{"draft-reply", strconv.FormatInt(f.parentID, 10), "--from", testutil.IMAPTestUsername, "--body", "test", "--attach", missing}, Grant: &agentgrant.Grant{}}
	require.EqualError(t, a.runCLIReplyDraft(t.Context(), req, nil), "not_permitted")
	req.Grant = nil
	require.EqualError(t, a.runCLIReplyDraft(t.Context(), req, nil), "invalid_attachment")
	req.Args = []string{"draft-compose", "--conversation", "42", "--attach", missing}
	require.EqualError(t, a.runCLIComposeDraft(t.Context(), req, nil), "invalid_args")
}
func TestDraftFilesIMAP(t *testing.T) {
	f := newDraftReplyFixture(t)
	a := f.grantedAdapter()
	path := draftTestFile(t, a)
	command := newDraftReplyCommand()
	args := []string{strconv.FormatInt(f.parentID, 10), "--from", testutil.IMAPTestUsername, "--body", "initial", "--attach", path + ":résumé.pdf", "--attach", path + ":résumé.pdf", "--json"}
	require.NoError(t, command.ParseFlags(args))
	argv, err := daemonCLIArgsFromCobra(command, command.Flags().Args())
	require.NoError(t, err)
	var output string
	emit := func(e api.CLIRunEvent) error { output = e.Data; return nil }
	require.NoError(t, a.runCLIReplyDraft(t.Context(), api.CLIRunRequest{Args: append(argv, "--validate-only")}, emit))
	_, err = os.Stat(a.config.AttachmentsDir())
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NoError(t, a.runCLIReplyDraft(t.Context(), api.CLIRunRequest{Args: argv}, emit))
	var created draftReplyOutput
	require.NoError(t, json.Unmarshal([]byte(output), &created))
	expected := draftAttachmentInfo{Filename: "résumé.pdf", Size: 8, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("approved")))}
	assert.Equal(t, []draftAttachmentInfo{expected, expected}, created.Attachments)
	require.NoError(t, os.Remove(path))
	events, err := runReviewLifecycle(t, a, "draft-edit", created.DraftID, "--revision", "1", "--body", "keep", "--json")
	require.NoError(t, err)
	var edited draftLifecycleOutput
	require.NoError(t, json.Unmarshal([]byte(events[0].Data), &edited))
	assert.Equal(t, created.Attachments, edited.Attachments)
	assert.Contains(t, edited.RawMIME, "In-Reply-To:")
	refs, err := a.store.MessageMIMEAttachmentsContext(t.Context(), edited.MessageID)
	require.NoError(t, err)
	require.Len(t, refs, 2)
	assert.NotEqual(t, refs[0].SourcePartKey, refs[1].SourcePartKey)
	require.NoError(t, os.WriteFile(path, []byte("replacement"), 0600))
	_, err = runReviewLifecycle(t, a, "draft-edit", created.DraftID, "--revision", "2", "--body", "replace", "--attach", path+":updated.pdf", "--json")
	require.NoError(t, err)
	events, err = runReviewLifecycle(t, a, "draft-get", created.DraftID)
	require.NoError(t, err)
	assert.Contains(t, events[0].Data, "updated.pdf")
	assert.Contains(t, events[0].Data, fmt.Sprintf("%x", sha256.Sum256([]byte("replacement"))))
	assert.NotContains(t, events[0].Data, "résumé.pdf")
}

// Keep the provider busy beyond the local evidence deadline. These fixtures
// use real network connections and SQLite, outside a synctest bubble.
func delayDraftReadback() {
	time.Sleep(6 * time.Second) //nolint:kennlint // sleeptest: wait for the receipt context to expire during provider readback.
}

type slowDraftFetchSession struct {
	imapserver.Session
}

func (s slowDraftFetchSession) Fetch(w *imapserver.FetchWriter, set imap.NumSet, opts *imap.FetchOptions) error {
	if len(opts.BodySection) > 0 {
		delayDraftReadback()
	}
	if err := s.Session.Fetch(w, set, opts); err != nil {
		return fmt.Errorf("fetch draft: %w", err)
	}
	return nil
}

func TestDraftFilesIMAPSlowReadback(t *testing.T) {
	addr, _ := startReviewCustomIMAPServer(t, func(session imapserver.Session) imapserver.Session {
		return slowDraftFetchSession{Session: session}
	})
	f := newReviewDraftReplyFixtureAtAddr(t, addr)
	a := f.grantedAdapter()
	path := draftTestFile(t, a)
	created := createReviewDraft(t, f, a, "initial")
	_, err := runReviewLifecycle(t, a, "draft-edit", created.DraftID, "--revision", "1", "--body", "updated", "--attach", path, "--json")
	require.NoError(t, err)
	draft, err := f.store.GetIMAPDraftContext(t.Context(), created.DraftID)
	require.NoError(t, err)
	assert.Equal(t, int64(2), draft.Revision)
	assert.Nil(t, draft.Pending)
}

func TestDraftFilesIMAPRecovery(t *testing.T) {
	for _, mode := range []string{"ok", "altered", "published", "missing"} {
		t.Run(mode, func(t *testing.T) {
			f, user := newDraftRecoveryFixture(t)
			draftTestFile(t, f.adapter)
			build := func(content string) []byte {
				d, err := imaplib.BuildCompose(imaplib.ComposeOptions{From: "alice@example.com", To: []string{"bob@example.com"}, Body: "text", Attachments: []imaplib.ForwardAttachment{{Filename: "test.pdf", Content: []byte(content)}}}, time.Now(), "draft@example.com")
				require.NoError(t, err)
				return d.Raw
			}
			candidate := build("approved")
			if mode != "missing" {
				raw := candidate
				if mode != "ok" {
					raw = build("tampered")
				}
				testutil.AppendIMAPRawMessage(t, user, "Drafts", raw)
				reviewStoreFlagsForLifecycle(t, f.config.Addr(), 2, imap.StoreFlagsAdd, imap.FlagDraft)
			}
			next := recoveryUIDNext(t, f)
			_, err := f.store.ClaimIMAPDraftContext(t.Context(), f.draft.DraftID, 1, store.IMAPDraftOperationEdit, candidate)
			require.NoError(t, err)
			receipt := store.IMAPDraftReceipt{SourceID: f.source.ID, Mailbox: "Drafts", UIDValidity: 1, UID: 2}
			require.NoError(t, f.store.RecordIMAPDraftOutcomeContext(t.Context(), f.draft.DraftID, 1, "append_uidplus", &receipt))
			revision := "1"
			if mode == "published" {
				publishRecoveryReplacement(t, f, candidate)
				revision = "2"
			}
			events, err := runReviewLifecycle(t, f.adapter, draftRecoverCommand, f.draft.DraftID, "--revision", revision, "--json")
			if mode == "ok" {
				require.NoError(t, err)
				assert.Contains(t, events[0].Data, "test.pdf")
				assert.Equal(t, uint32(1), reviewDraftMailboxCount(t, f.config.Addr()))
			} else {
				require.ErrorContains(t, err, "attachment_verification_failed")
				assert.Equal(t, next-1, reviewDraftMailboxCount(t, f.config.Addr()))
				latest, err := f.store.GetIMAPDraftContext(t.Context(), f.draft.DraftID)
				require.NoError(t, err)
				require.NotNil(t, latest.Pending)
			}
			assert.Equal(t, next, recoveryUIDNext(t, f))
		})
	}
}

type draftFileGmail struct {
	*scriptedGmailDraftClient

	observed *gmail.Draft
	mode     string
}

func (c *draftFileGmail) CreateDraft(ctx context.Context, raw []byte, thread string) (*gmail.Draft, error) {
	d, err := c.scriptedGmailDraftClient.CreateDraft(ctx, raw, thread)
	c.observed = d
	return d, err
}
func (c *draftFileGmail) UpdateDraft(_ context.Context, id string, raw []byte, thread string) (*gmail.Draft, error) {
	c.updateCalls++
	if c.mode == "uncertain" && c.updateCalls == 1 {
		return nil, &gmail.DraftWriteError{State: gmail.DraftStateRemoteUnknown, Code: "remote_unknown", Err: errors.New("timeout")}
	}
	c.observed = &gmail.Draft{ID: id, Message: gmail.RawMessage{ID: "updated", Raw: raw, ThreadID: thread}}
	return c.observed, nil
}
func (c *draftFileGmail) GetDraft(context.Context, string) (*gmail.Draft, error) {
	c.getCalls++
	d := *c.observed
	switch c.mode {
	case "read":
		return nil, errors.New("read failed")
	case "draft":
		d.ID = "stale"
	case "message":
		d.Message.ID = "stale"
	case "slow":
		if d.Message.ID == "updated" {
			delayDraftReadback()
		}
	case "altered", "different", "omit", "repeat":
		if d.Message.ID == "updated" {
			d.Message.Raw = gmailDraftTestRawWithAttachment("changed@example.test")
		}
	}
	return &d, nil
}
func TestDraftFilesGmail(t *testing.T) {
	for _, mode := range []string{"read", "draft", "message", "altered", "different", "omit", "repeat", "slow", "uncertain", "ok"} {
		t.Run(mode, func(t *testing.T) {
			f := newSQLiteGmailDraftTestFixture(t)
			path := draftTestFile(t, f.adapter)
			client := &draftFileGmail{scriptedGmailDraftClient: f.client, mode: mode}
			f.adapter.gmailDraftClientFactory = func(context.Context, *store.Source) (gmail.DraftAPI, error) { return client, nil }
			var output string
			err := f.adapter.runCLIComposeDraft(t.Context(), api.CLIRunRequest{Args: []string{"draft-compose", "--source-id", strconv.FormatInt(f.source.ID, 10), "--from", f.source.Identifier, "--to", "user@example.test", "--bcc", "copy@example.test", "--body", "test", "--attach", path, "--json"}}, func(e api.CLIRunEvent) error { output = e.Data; return nil })
			assert.Equal(t, 1, client.createCalls)
			assert.Equal(t, 1, client.getCalls)
			var created gmailDraftReplyOutput
			require.NoError(t, json.Unmarshal([]byte(output), &created))
			if mode == "draft" || mode == "message" || mode == "read" {
				require.ErrorContains(t, err, gmailDraftStatusLocalFailed)
				assert.True(t, created.ManualReconciliation)
				assert.Empty(t, created.Attachments)
				assert.NotEmpty(t, created.GmailMessageID)
				return
			}
			require.NoError(t, err)
			require.Len(t, created.Attachments, 1)
			require.NoError(t, os.Remove(path))
			edit := func() error {
				_, err := runReviewLifecycle(t, f.adapter, "draft-edit", created.DraftID, "--revision", "1", "--body", "keep", "--json")
				return err
			}
			if mode == "altered" || mode == "different" {
				require.Error(t, edit())
				require.ErrorContains(t, edit(), "attachment_verification_failed")
				pending, err := f.store.GetGmailDraftContext(t.Context(), created.DraftID)
				require.NoError(t, err)
				require.NotNil(t, pending.Pending)
				client.mode = "ok"
			}
			switch mode {
			case "omit", "repeat":
				require.NoError(t, os.WriteFile(path, []byte("replaced"), 0600))
				args := []string{"draft-edit", created.DraftID, "--revision", "1", "--body", "keep", "--json"}
				withFile := append(append([]string{}, args...), "--attach", path)
				_, err := runReviewLifecycle(t, f.adapter, withFile...)
				require.ErrorContains(t, err, "accepted_local_failed")
				require.NoError(t, os.Remove(path))
				client.mode = "ok"
				if mode == "repeat" {
					args = withFile
				}
				events, err := runReviewLifecycle(t, f.adapter, args...)
				require.ErrorContains(t, err, "revision_mismatch")
				require.Len(t, events, 1)
				var recovered gmailDraftLifecycleOutput
				require.NoError(t, json.Unmarshal([]byte(events[0].Data), &recovered))
				assert.Equal(t, "recovered", recovered.Status)
				assert.Equal(t, int64(2), recovered.Revision)
				created.Attachments[0].SHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte("replaced")))
				assert.Equal(t, created.Attachments, recovered.Attachments)
				assert.Equal(t, 1, client.updateCalls)
			case "different":
				_, err := runReviewLifecycle(t, f.adapter, "draft-edit", created.DraftID, "--revision", "1", "--body", "keep", "--attach", path+".missing", "--json")
				require.ErrorContains(t, err, "revision_mismatch")
				assert.Equal(t, 1, client.updateCalls)
			case "uncertain":
				require.ErrorContains(t, edit(), "remote_unknown")
				require.NoError(t, os.WriteFile(path, []byte("second"), 0600))
				_, err := runReviewLifecycle(t, f.adapter, "draft-edit", created.DraftID, "--revision", "1", "--body", "keep", "--attach", path, "--json")
				require.NoError(t, err)
				assert.Equal(t, 2, client.updateCalls)
				created.Attachments = []draftAttachmentInfo{{Filename: filepath.Base(path), Size: 6, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("second")))}}
			default:
				require.NoError(t, edit())
				assert.Equal(t, 1, client.updateCalls)
			}
			draft, err := f.store.GetGmailDraftContext(t.Context(), created.DraftID)
			require.NoError(t, err)
			assert.Nil(t, draft.Pending)
			events, err := runReviewLifecycle(t, f.adapter, "draft-get", created.DraftID, "--json")
			require.NoError(t, err)
			var outputDraft gmailDraftLifecycleOutput
			require.NoError(t, json.Unmarshal([]byte(events[0].Data), &outputDraft))
			assert.Equal(t, created.Attachments, outputDraft.Attachments)
			assert.Contains(t, outputDraft.RawMIME, "copy@example.test")
			assert.Equal(t, int64(2), outputDraft.Revision)
		})
	}
}

func TestDraftFilesGmailSuperseded(t *testing.T) {
	for _, op := range []string{"draft-edit", "draft-delete"} {
		for _, receipt := range []string{"accepted", "unknown"} {
			t.Run(op+"/"+receipt, func(t *testing.T) {
				f := newSQLiteGmailDraftTestFixture(t)
				path := draftTestFile(t, f.adapter)
				client := &draftFileGmail{scriptedGmailDraftClient: f.client, mode: "ok"}
				f.adapter.gmailDraftClientFactory = func(context.Context, *store.Source) (gmail.DraftAPI, error) { return client, nil }
				draft := f.seedDraft(t)
				client.observed = f.client.getDraft
				client.mode = "altered"
				if receipt == "unknown" {
					client.mode = "uncertain"
				}
				_, err := runReviewLifecycle(t, f.adapter, "draft-edit", draft.DraftID, "--revision", "1", "--body", "pending", "--attach", path, "--json")
				require.Error(t, err)
				pending, err := f.store.GetGmailDraftContext(t.Context(), draft.DraftID)
				require.NoError(t, err)
				require.NotNil(t, pending.Pending)
				if receipt == "accepted" {
					require.Equal(t, "updated", pending.Pending.ReplacementGmailMessageID)
				}
				client.mode = "ok"
				client.observed = &gmail.Draft{ID: draft.CurrentReceipt.GmailDraftID, Message: gmail.RawMessage{
					ID: "external", ThreadID: draft.CurrentReceipt.ThreadID, Raw: gmailDraftTestRawWithAttachment("external@example.test"),
				}}
				events, err := f.lifecycle(t, op, draft, "another edit")
				require.ErrorContains(t, err, "changed_externally")
				require.Len(t, events, 1)
				assert.Contains(t, events[0].Data, "changed_externally")
				assert.Equal(t, 1, client.updateCalls)
				assert.Zero(t, client.deleteCalls)
				latest, err := f.store.GetGmailDraftContext(t.Context(), draft.DraftID)
				require.NoError(t, err)
				require.Nil(t, latest.Pending)
				assert.Equal(t, int64(2), latest.Revision)
				assert.Equal(t, "external", latest.CurrentReceipt.GmailMessageID)
				_, err = f.lifecycle(t, "draft-delete", latest, "")
				require.NoError(t, err)
				assert.Equal(t, 1, client.deleteCalls)
			})
		}
	}
}
