package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.kenn.io/msgvault/internal/attachmentpolicy"
	"go.kenn.io/msgvault/internal/gmail"
	imaplib "go.kenn.io/msgvault/internal/imap"
	msgmime "go.kenn.io/msgvault/internal/mime"
	"go.kenn.io/msgvault/internal/store"
)

// forwardDraftAttachmentWrites validates retained references without writing any blobs.
func (a *storeAPIAdapter) forwardDraftAttachmentWrites(ctx context.Context, currentMessageID int64, replacement imaplib.ReplyDraft) ([]store.AttachmentWrite, error) {
	if !imaplib.IsGeneratedForward(replacement.Raw) {
		return nil, nil
	}
	refs, err := a.store.MessageMIMEAttachmentsContext(ctx, currentMessageID)
	if err != nil {
		return nil, err
	}
	return prepareIMAPDraftAttachmentWrites(ctx, replacement.Parsed, refs)
}

// matchForwardAttachmentRef prefers the first unused keyed row with the part's
// metadata, then a keyless legacy row. Part keys are not compared: a forward
// numbers its parts differently from the message its rows came from.
func matchForwardAttachmentRef(part msgmime.Attachment, refs []store.AttachmentRef, used []bool) int {
	named, legacy := -1, -1
	for i, ref := range refs {
		if !strings.EqualFold(ref.ContentHash, part.ContentHash) {
			continue
		}
		if ref.SourcePartKey != "" {
			// Keyed rows record one occurrence each, with its own Content-ID.
			if !used[i] && ref.Filename == part.Filename && ref.ContentID == part.ContentID {
				return i
			}
			continue
		}
		// Keyless legacy rows are unique per hash, keep only the first part's
		// metadata and may lack a Content-ID, so one may back several identical parts.
		if named < 0 && ref.Filename == part.Filename && (ref.ContentID == "" || ref.ContentID == part.ContentID) {
			named = i
		}
		if legacy < 0 {
			legacy = i
		}
	}
	if named >= 0 {
		return named
	}
	return legacy
}

// prepareIMAPDraftAttachmentWrites binds generated MIME occurrences to the
// catalog references that already own their bytes. A hash by itself never
// creates a new catalog reference.
func prepareIMAPDraftAttachmentWrites(ctx context.Context, parsed *msgmime.Message, refs []store.AttachmentRef) ([]store.AttachmentWrite, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if parsed == nil {
		return nil, errors.New("parse generated draft before preparing attachments")
	}
	writes := make([]store.AttachmentWrite, 0, len(parsed.Attachments))
	used := make([]bool, len(refs))
	for _, part := range parsed.Attachments {
		if part.Size == 0 {
			continue // sync stores no row for an empty part
		}
		refIndex := matchForwardAttachmentRef(part, refs, used)
		if refIndex < 0 {
			return nil, fmt.Errorf("generated attachment %q (%s) has no retained catalog reference", part.Filename, part.PartKey)
		}
		ref := refs[refIndex]
		used[refIndex] = true
		if ref.State != "" && ref.State != attachmentpolicy.StateStored {
			return nil, fmt.Errorf("attachment %q is %s", ref.Filename, ref.State)
		}
		writes = append(writes, attachmentWriteFromRef(part, ref))
	}
	return writes, nil
}

func isStoredAttachmentRef(ref store.AttachmentRef) bool {
	return ref.StoragePath != "" &&
		(ref.State == "" || ref.State == attachmentpolicy.StateStored) &&
		ref.SkipReason == ""
}

func attachmentWriteFromRef(part msgmime.Attachment, ref store.AttachmentRef) store.AttachmentWrite {
	role, roleSource := store.AttachmentRoleFromMIME(part.Disposition, part.IsInline, part.ContentID)
	return store.AttachmentWrite{
		Filename:      part.Filename,
		MIMEType:      part.ContentType,
		StoragePath:   ref.StoragePath,
		ContentHash:   strings.ToLower(ref.ContentHash),
		Size:          int64(part.Size),
		MediaType:     ref.MediaType,
		Width:         ref.Width,
		Height:        ref.Height,
		DurationMS:    ref.DurationMS,
		Metadata:      ref.Metadata,
		Role:          role,
		RoleSource:    roleSource,
		SourcePartKey: part.PartKey,
		ContentID:     part.ContentID,
		State:         ref.State,
		SkipReason:    ref.SkipReason,
	}
}

const draftAttachmentBudget = 10 << 20

type draftFileSpec struct{ path, name string }

func parseDraftAttachment(spec string, hasValue bool, rest *[]string) (draftFileSpec, error) {
	if !hasValue && len(*rest) > 0 {
		spec, *rest = (*rest)[0], (*rest)[1:]
	}
	volume := filepath.VolumeName(spec)
	path, name, renamed := strings.Cut(spec[len(volume):], ":")
	path = volume + path
	if !renamed {
		name = filepath.Base(path)
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.TrimSpace(name) == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\:") || strings.IndexFunc(name, unicode.IsControl) >= 0 || !utf8.ValidString(name) {
		return draftFileSpec{}, errors.New("--attach requires an absolute clean path[:filename] with a valid basename")
	}
	return draftFileSpec{path, name}, nil
}

func readDraftFile(roots []string, path string, remaining int64) ([]byte, error) {
	for _, dir := range roots {
		rel, err := filepath.Rel(dir, path)
		if err != nil || !filepath.IsAbs(dir) || !filepath.IsLocal(rel) {
			continue
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, err
		}
		defer func() { _ = root.Close() }()
		before, err := root.Stat(rel)
		if err != nil {
			return nil, err
		}
		if !before.Mode().IsRegular() {
			return nil, errors.New("attachment must be a regular file")
		}
		f, err := root.Open(rel)
		if err != nil {
			return nil, err
		}
		defer func() { _ = f.Close() }()
		info, err := f.Stat()
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() || !os.SameFile(before, info) {
			return nil, errors.New("attachment changed during open")
		}
		data, err := io.ReadAll(io.LimitReader(f, remaining+1))
		if err != nil {
			return nil, err
		}
		if int64(len(data)) > remaining {
			return nil, errors.New("draft attachments exceed 10 MiB combined")
		}
		return data, nil
	}
	return nil, errors.New("attachment path is outside configured drafts.attachment_roots")
}

func (a *storeAPIAdapter) draftFiles(specs []draftFileSpec) ([]imaplib.ForwardAttachment, error) {
	var files []imaplib.ForwardAttachment
	remaining := int64(draftAttachmentBudget)
	for _, spec := range specs {
		if a.config == nil {
			return nil, errors.New("draft attachments disabled")
		}
		data, err := readDraftFile(a.config.Drafts.AttachmentRoots, spec.path, remaining)
		if err != nil {
			return nil, err
		}
		remaining -= int64(len(data))
		media := mime.TypeByExtension(filepath.Ext(spec.name))
		if media == "" || strings.HasPrefix(media, "multipart/") {
			media = "application/octet-stream"
		}
		files = append(files, imaplib.ForwardAttachment{Filename: spec.name, ContentType: media, Content: data})
	}
	return files, nil
}

type draftAttachmentInfo struct {
	Filename string `json:"filename"`
	Size     int    `json:"size"`
	SHA256   string `json:"sha256"`
}

func draftAttachmentMetadata(parsed *msgmime.Message) []draftAttachmentInfo {
	var infos []draftAttachmentInfo
	for _, part := range parsed.Attachments {
		infos = append(infos, draftAttachmentInfo{Filename: part.Filename, Size: part.Size, SHA256: part.ContentHash})
	}
	return infos
}

func archivedDraftAttachments(status string, raw []byte) []draftAttachmentInfo {
	switch status {
	case "ok", "edited", "recovered":
		if parsed, err := msgmime.Parse(raw); err == nil {
			return draftAttachmentMetadata(parsed)
		}
	}
	return nil
}

func draftAttachmentText(files []draftAttachmentInfo) string {
	var out strings.Builder
	for _, file := range files {
		fmt.Fprintf(&out, "attachment %q (%d bytes) SHA-256 %s\n", file.Filename, file.Size, file.SHA256)
	}
	return out.String()
}

func verifyDraftAttachments(want *msgmime.Message, raw []byte) ([]draftAttachmentInfo, error) {
	observed, err := msgmime.Parse(raw)
	if err != nil {
		return nil, err
	}
	return verifyParsedDraftAttachments(want, observed)
}

// Compare a multiset so repeated names and repeated bytes count separately.
func verifyParsedDraftAttachments(want, observed *msgmime.Message) ([]draftAttachmentInfo, error) {
	counts := map[draftAttachmentInfo]int{}
	for _, info := range draftAttachmentMetadata(want) {
		counts[info]++
	}
	files := draftAttachmentMetadata(observed)
	if len(files) != len(want.Attachments) {
		return nil, errors.New("stored draft attachment count changed")
	}
	for _, info := range files {
		if counts[info] == 0 {
			return nil, errors.New("stored draft attachment mismatch")
		}
		counts[info]--
	}
	return files, nil
}

func verifyIMAPDraft(ctx context.Context, client *imaplib.Client, receipt store.IMAPDraftReceipt, want *msgmime.Message) ([]draftAttachmentInfo, error) {
	if len(want.Attachments) == 0 {
		return nil, nil
	}
	raw, err := client.ReadDraft(ctx, draftProviderReceipt(receipt))
	if err != nil {
		return nil, err
	}
	return verifyDraftAttachments(want, raw)
}

func verifyGmailDraft(ctx context.Context, client gmail.DraftAPI, receipt store.GmailDraftReceipt, want *msgmime.Message) ([]draftAttachmentInfo, error) {
	observed, err := client.GetDraft(ctx, receipt.GmailDraftID)
	if err != nil {
		return nil, err
	}
	if observed == nil || observed.ID == "" || observed.ID != receipt.GmailDraftID || observed.Message.ID == "" || observed.Message.ID != receipt.GmailMessageID {
		return nil, errors.New("stored Gmail draft receipt mismatch")
	}
	return verifyDraftAttachments(want, observed.Message.Raw)
}

func (a *storeAPIAdapter) withDraftFiles(ctx context.Context, target *draftReplyTarget, draft imaplib.ReplyDraft, run func(context.Context) error) error {
	if len(draft.Parsed.Attachments) == 0 {
		return run(ctx)
	}
	return runWithAttachmentMutation(ctx, a.attachmentMaintenance, func(ctx context.Context) error {
		writes, err := gmailDraftAttachmentWrites(a.config, draft.Parsed.Attachments)
		if err != nil {
			return draftReplyError("attachment_storage_failed", err)
		}
		target.attachmentWrites = &writes
		return run(ctx)
	})
}

func (a *storeAPIAdapter) replacementAttachmentWrites(ctx context.Context, current int64, draft imaplib.ReplyDraft, replace bool) ([]store.AttachmentWrite, error) {
	if len(draft.Parsed.Attachments) == 0 || (!replace && imaplib.IsGeneratedForward(draft.Raw)) {
		return a.forwardDraftAttachmentWrites(ctx, current, draft)
	}
	retained, err := a.storedDraftRefs(ctx, current)
	if err != nil {
		return nil, err
	}
	return gmailObservedAttachmentWrites(a.config, draft.Parsed.Attachments, retained)
}

func (a *storeAPIAdapter) storedDraftRefs(ctx context.Context, current int64) ([]store.AttachmentRef, error) {
	refs, err := a.store.MessageMIMEAttachmentsContext(ctx, current)
	if err != nil {
		return nil, err
	}
	var retained []store.AttachmentRef
	for _, ref := range refs {
		if isStoredAttachmentRef(ref) {
			retained = append(retained, ref)
		}
	}
	return retained, nil
}

func (a *storeAPIAdapter) withAttachmentParts(ctx context.Context, parsed *msgmime.Message, run func(context.Context) error) error {
	if parsed == nil || len(parsed.Attachments) == 0 {
		return run(ctx)
	}
	return runWithAttachmentMutation(ctx, a.attachmentMaintenance, run)
}
