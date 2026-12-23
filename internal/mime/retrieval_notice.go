package mime

import (
	"bytes"
	"strconv"
	"strings"

	"github.com/emersion/go-message"
	"github.com/emersion/go-message/mail"
)

const RetrievalNoticePrefix = "Retrieval using the IMAP4 protocol failed for the following message: "

// IsRetrievalNotice checks only the outer headers. Outlook's substitute
// message has a server display name but no sender address or Message-ID.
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
	_, err = strconv.ParseUint(number, 10, 64)
	return err == nil
}
