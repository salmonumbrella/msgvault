package mime

import (
	stdmime "mime"
	"path/filepath"

	"github.com/nlink-jp/mailparse"
	"go.kenn.io/msgvault/internal/textutil"
)

// AddWinmailFiles appends files for storage while leaving the original MIME parts first.
func (m *Message) AddWinmailFiles() {
	const maxParts = 10_000
	for i, n := 0, len(m.Attachments); i < n && len(m.Attachments) < maxParts; i++ {
		b := m.Attachments[i].Content
		if len(b) < 4 || mailparse.Detect(b[:4]) != mailparse.FormatTNEF {
			continue
		}
		// Allow two decoded copies at each of the decoder's four nesting levels.
		size := int64(len(b))
		if decoded, err := mailparse.ParseBytes(b, mailparse.Options{
			MaxSize: size, MaxParts: maxParts, MaxDecoded: max(mailparse.DefaultMaxDecoded, 8*size),
		}); err == nil {
			m.Attachments = appendTNEFFiles(m.Attachments, "tnef:"+m.Attachments[i].PartKey, decoded)
		}
	}
	m.Attachments = m.Attachments[:min(len(m.Attachments), maxParts)]
}

func appendTNEFFiles(parts []Attachment, key string, m *mailparse.Message) []Attachment {
	for _, warning := range m.Warnings {
		if warning.Code == mailparse.WarnDecodedLimit {
			return parts // The decoder may have returned partial file bytes.
		}
	}
	for _, file := range m.Attachments {
		if file.Data == nil {
			if file.Message != nil {
				parts = appendTNEFFiles(parts, key+"/"+file.Part, file.Message)
			}
			continue
		}
		mediaType := file.MediaType
		if mediaType == fallbackContentType {
			if typ, _, err := stdmime.ParseMediaType(stdmime.TypeByExtension(filepath.Ext(file.Filename))); err == nil {
				mediaType = typ
			}
		}
		parts = append(parts, Attachment{
			Filename: textutil.ReplaceNUL(file.Filename), ContentType: textutil.ReplaceNUL(mediaType), ContentID: file.ContentID,
			Disposition: file.Disposition, IsInline: file.Inline,
			PartKey: key + "/" + file.Part, Size: len(file.Data),
			ContentHash: partHash(file.Data), Content: file.Data,
		})
	}
	return parts
}
