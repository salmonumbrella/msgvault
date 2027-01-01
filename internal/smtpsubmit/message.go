package smtpsubmit

import (
	"bytes"
	"errors"
	"net/mail"
	"slices"
	"strings"

	messagemail "github.com/emersion/go-message/mail"
)

// Envelope is the complete set of bare mailbox addresses approved by the
// caller, including blind recipients. From may be an approved alias.
type Envelope struct {
	From       string
	Recipients []string
}

// prepare requires wire-format MIME. Remove whole blind fields (including
// continuations) from the original bytes so MIME and reply headers survive
// without a parse/render round trip. The caller supplies an owned
// recipient slice which we sort in place.
func prepare(raw []byte, approved Envelope) (string, []byte, error) {
	header, body, ok := bytes.Cut(raw, []byte("\r\n\r\n"))
	if !ok {
		return "", nil, errors.New("expected CRLF message")
	}
	for line := range bytes.SplitSeq(raw, []byte("\r\n")) {
		if len(line) > 998 || bytes.ContainsAny(line, "\r\n\x00") {
			return "", nil, errors.New("invalid SMTP message line")
		}
	}
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return "", nil, errors.New("invalid message headers")
	}
	h := m.Header
	from, err := h.AddressList("From")
	if err != nil || len(h["From"]) != 1 || len(from) != 1 || !mailbox(from[0].Address) || from[0].Address != approved.From {
		return "", nil, errors.New("unapproved From")
	}
	fields := messagemail.HeaderFromMap(h)
	ids, err := fields.MsgIDList("Message-ID")
	if err != nil || len(h["Message-Id"]) != 1 || len(ids) != 1 {
		return "", nil, errors.New("invalid Message-ID")
	}
	var recipients []string
	for _, key := range []string{"To", "Cc", "Bcc"} {
		for _, value := range h[key] {
			if key == "Bcc" && value == "" {
				continue
			}
			addresses, err := mail.ParseAddressList(value)
			if err != nil {
				return "", nil, errors.New("invalid recipient list")
			}
			for _, addr := range addresses {
				if !mailbox(addr.Address) {
					return "", nil, errors.New("invalid recipient")
				}
				recipients = append(recipients, addr.Address)
			}
		}
	}
	slices.Sort(approved.Recipients)
	slices.Sort(recipients)
	if len(recipients) == 0 || !slices.Equal(recipients, approved.Recipients) {
		return "", nil, errors.New("unapproved recipients")
	}

	var wire bytes.Buffer
	blind := false
	for line := range bytes.SplitSeq(header, []byte("\r\n")) {
		if len(line) == 0 {
			return "", nil, errors.New("empty header line")
		}
		if line[0] != ' ' && line[0] != '\t' {
			key, _, found := bytes.Cut(line, []byte(":"))
			if !found || len(key) == 0 || bytes.IndexFunc(key, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
				return "", nil, errors.New("invalid header name")
			}
			name := strings.ToLower(string(key))
			if name == "sender" || strings.HasPrefix(name, "resent-") {
				return "", nil, errors.New("unsupported sender or resent headers")
			}
			blind = name == "bcc"
		}
		if !blind {
			wire.Write(line)
			wire.WriteString("\r\n")
		}
	}
	wire.WriteString("\r\n")
	wire.Write(body)
	return ids[0], wire.Bytes(), nil
}

// net/mail unquotes local parts. Only accept bare ASCII addr-specs that
// remain valid when inserted verbatim into SMTP paths.
func mailbox(s string) bool {
	if strings.IndexFunc(s, func(r rune) bool { return r < 33 || r > 126 }) >= 0 {
		return false
	}
	addr, err := mail.ParseAddress(s)
	return err == nil && addr.Address == s && strings.Count(s, "@") == 1
}
