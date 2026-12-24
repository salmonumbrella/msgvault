package mime

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
)

const RetrievalNoticePrefix = "Retrieval using the IMAP4 protocol failed for the following message: "

var retrievalNoticeBody = regexp.MustCompile(
	`^The server couldn't retrieve the following message:\s+` +
		`Subject:\s+".*"\s+From:\s+".*"\s+\(".*"\)\s+Sent date:\s+\S+\s+\S+(?:\s+[AP]M)?\s+` +
		`The message hasn't been deleted\.\s+You might be able to view it using either Outlook or Outlook Web App\.\s+` +
		`You can also contact the sender to find out what the message says\.$`,
)

// IsRetrievalNotice recognizes Outlook's substitute message without
// matching mail that merely quotes the notice.
func IsRetrievalNotice(raw []byte) bool {
	entity, _ := message.Read(bytes.NewReader(raw))
	if entity == nil {
		return false
	}
	h := mail.Header{Header: entity.Header}
	subject, err := h.Subject()
	number, ok := strings.CutPrefix(subject, RetrievalNoticePrefix)
	if err != nil || !ok || h.Has("Message-ID") || strings.Contains(h.Get("From"), "@") {
		return false
	}
	if _, err := strconv.ParseUint(number, 10, 64); err != nil {
		return false
	}
	body, err := io.ReadAll(entity.Body)
	if err != nil {
		return false
	}
	return retrievalNoticeBody.Match(bytes.TrimSpace(body))
}
