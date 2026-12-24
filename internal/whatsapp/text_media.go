package whatsapp

import (
	"context"
	"errors"
	"io/fs"
	"mime"
	"os"
	"path"
	"regexp"
	"strings"

	"go.kenn.io/msgvault/internal/export"
	"go.kenn.io/msgvault/internal/store"
)

var textAttached = regexp.MustCompile(`^<\s*attached:\s*(.+?)\s*>$`)
var localizedAttached = regexp.MustCompile(`^<[\s\p{Zs}]*[\p{L}\p{M}][\p{L}\p{M}\p{Zs}'’‑-]*[:：][\s\p{Zs}]*(.+?)[\s\p{Zs}]*>$`)
var localizedSuffix = regexp.MustCompile(`^(.+)\p{Zs}\([\p{L}\p{M}][\p{L}\p{M}\p{Zs}'’‑-]*\)$`)
var textOmitted = regexp.MustCompile(`\x{200e}[\p{L} ]{2,40} omitted(?: \x{200e}<This message was edited>)?$`)

func localizedMediaRef(marker string) string {
	match := localizedAttached.FindStringSubmatch(marker)
	if match == nil {
		match = localizedSuffix.FindStringSubmatch(marker)
	}
	if match == nil {
		return ""
	}
	return match[1]
}

// Export paths are portable relative names. Reject Windows drives and
// backslashes as well as POSIX traversal before accessing the root.
func validMediaRef(ref string) bool {
	return fs.ValidPath(ref) && !strings.ContainsAny(ref, "\\:\x00")
}

func importTextMedia(ctx context.Context, st *store.Store, root *os.Root, messageID int64, body string, opts TextOptions, summary *TextSummary) error {
	var existing map[string]bool
	for line := range strings.SplitSeq(body, "\n") {
		marker := strings.TrimSpace(strings.TrimLeft(line, "\u200e\u200f"))
		if strings.EqualFold(marker, "<Media omitted>") || textOmitted.MatchString(strings.TrimSpace(line)) {
			summary.MediaOmitted++
			continue
		}
		var ref string
		localized := false
		if match := textAttached.FindStringSubmatch(marker); match != nil {
			ref = strings.TrimSpace(match[1])
		} else if name, ok := strings.CutSuffix(marker, " (file attached)"); ok {
			ref = name
		} else {
			ref = localizedMediaRef(marker)
			// Unsupported English placeholders stay skipped even if the file exists.
			// With no match, the whole marker is the label.
			label := marker[:strings.LastIndex(marker, ref)]
			if strings.HasPrefix(label, "<") && (strings.Contains(label, "attached") || strings.Contains(label, "omitted")) {
				summary.MediaSkipped++
				continue
			}
			localized = true
		}
		if !validMediaRef(ref) {
			if !localized {
				summary.MediaSkipped++
			}
			continue
		}
		if existing == nil {
			refs, err := st.MessageMIMEAttachmentsContext(ctx, messageID)
			if err != nil {
				return err
			}
			existing = make(map[string]bool, len(refs))
			for _, a := range refs {
				if a.ContentHash != "" {
					existing[a.SourcePartKey] = true
				}
			}
		}
		key := "whatsapp_txt:" + textHash(ref)
		if existing[key] {
			summary.MediaStored++
			continue
		}
		var info fs.FileInfo
		err := fs.ErrNotExist
		if root != nil {
			info, err = root.Stat(ref)
		}
		if err != nil || !info.Mode().IsRegular() {
			switch {
			case localized && err != nil: // No file confirmed this marker.
			case errors.Is(err, fs.ErrNotExist):
				summary.MediaMissing++
			default:
				summary.MediaSkipped++
			}
			continue
		}
		const limit = 100 << 20
		if info.Size() > limit {
			summary.MediaOversized++
			continue
		}
		f, err := root.Open(ref)
		if err != nil {
			summary.MediaSkipped++
			continue
		}
		info, err = f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			_ = f.Close()
			summary.MediaSkipped++
			continue
		}
		storage, hash, size, err := export.StoreAttachmentStream(ctx, opts.AttachmentsDir, f, limit)
		closeErr := f.Close()
		if errors.Is(err, export.ErrAttachmentTooLarge) {
			summary.MediaOversized++
			continue
		}
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		mimeType := mime.TypeByExtension(path.Ext(ref))
		if mimeType == "" {
			mimeType = "application/octet-stream"
		}
		if err := st.UpsertAttachmentRecordWithStats(ctx, messageID, store.AttachmentWrite{
			Filename: path.Base(ref), MIMEType: mimeType, StoragePath: storage, ContentHash: hash, Size: size,
			Role: store.AttachmentRoleStandalone, RoleSource: store.AttachmentRoleSourceImporterSemantics, SourcePartKey: key,
		}, true); err != nil {
			return err
		}
		existing[key] = true
		summary.MediaStored++
	}
	return nil
}
