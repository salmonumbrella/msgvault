package mime

import (
	stdmime "mime"
	"path/filepath"

	"github.com/nlink-jp/mailparse"
	"go.kenn.io/msgvault/internal/textutil"
)

// AddWinmailFiles appends files for storage while leaving the original MIME parts first.
// It reports whether damage or a limit may have left files out.
func (m *Message) AddWinmailFiles() (partial bool) {
	const maxParts = 10_000
	for i, n := 0, len(m.Attachments); i < n; i++ {
		b := m.Attachments[i].Content
		if len(b) < 4 || mailparse.Detect(b[:4]) != mailparse.FormatTNEF {
			continue
		}
		if len(m.Attachments) >= maxParts {
			partial = true
			break
		}
		// Allow two decoded copies at each of the decoder's four nesting levels.
		size := int64(len(b))
		decoded, err := mailparse.ParseBytes(b, mailparse.Options{
			MaxSize: size, MaxParts: maxParts, MaxDecoded: max(mailparse.DefaultMaxDecoded, 8*size),
		})
		if err != nil {
			partial = true
			continue
		}
		for _, w := range decoded.AllWarnings() {
			switch w.Code {
			case mailparse.WarnTNEFDamaged, mailparse.WarnPartLimit, mailparse.WarnDecodedLimit:
				partial = true
			}
		}
		m.Attachments = appendTNEFFiles(m.Attachments, "tnef:"+m.Attachments[i].PartKey, decoded)
	}
	if len(m.Attachments) > maxParts {
		m.Attachments = m.Attachments[:maxParts]
		return true
	}
	return partial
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
