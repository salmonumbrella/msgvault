package mime

import (
	"bytes"
	"io"
	"strconv"
	"strings"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
)

const RetrievalNoticePrefix = "Retrieval using the IMAP4 protocol failed for the following message: "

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
	const opening = "The server couldn't retrieve the following message:"
	const closing = "You can also contact the sender to find out what the message says."
	body, err := io.ReadAll(entity.Body)
	if err != nil {
		return false
	}
	text := strings.Join(strings.Fields(string(body)), " ")
	return strings.HasPrefix(text, opening) && strings.HasSuffix(text, closing)
}
