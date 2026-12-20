package identifiers

import (
	"regexp"
	"strings"

	"go.kenn.io/msgvault/internal/textimport"
)

// DraftProbe contains only fields resolved by the daemon, including recipients
// inferred from a reply or the current version of a managed draft.
type DraftProbe struct {
	Parent, Current, Conversation int64
	ChatReply, Subject, Body      string
	Recipients                    []string
}

type DraftReview struct {
	Incomplete bool   `json:"incomplete,omitempty"`
	Token      string `json:"token"`
	Pending    bool   `json:"pending"`
}

var (
	unlabelledNumber = regexp.MustCompile(`\+?\b[0-9](?:[ ().-]*[0-9]){2,19}\b`)
	mailbox          = regexp.MustCompile(`(?i)[a-z0-9._%+'-]+@[a-z0-9.-]+[a-z0-9]`)
	bareBIC          = regexp.MustCompile(`(?i)\b[A-Z]{6}[A-Z0-9]{2}(?:[A-Z0-9]{3})?\b`)
)

// Candidates includes speculative matches for pending values. The second
// result reports whether the draft itself contains recognizable identifiers.
func (d DraftProbe) Candidates() ([]Claim, bool) {
	text := d.Subject + "\n" + d.Body + "\n" + strings.Join(d.Recipients, "\n")
	list := Scan(text, "")
	for _, n := range unlabelledNumber.FindAllString(text, -1) {
		value := separators.Replace(n)
		list = append(list, Claim{"account", value})
		if len(value) == 9 {
			list = append(list, Claim{"routing", value})
		}
		if len(value) == 6 {
			list = append(list, Claim{"sort_code", value})
		}
		if v, err := textimport.NormalizePhone(n); err == nil {
			list = append(list, Claim{"phone", v})
		}
	}
	for _, v := range mailbox.FindAllString(text, -1) {
		v = strings.ToLower(v)
		_, host, _ := strings.Cut(v, "@")
		list = append(list, Claim{"reply_to", v}, Claim{"reply_address", v}, Claim{"domain", host})
	}
	// Ordinary words like "tomorrow" match the bare BIC pattern. Only a
	// labelled BIC or a match against pending evidence warrants a prompt.
	identified := len(list) != 0
	for _, v := range bareBIC.FindAllString(text, -1) {
		list = append(list, Claim{"bic", strings.ToUpper(v)})
	}
	for _, v := range link.FindAllString(text, -1) {
		if u := paymentURL(v, true); u != "" {
			list = append(list, Claim{"payment_link", u})
		}
	}
	return list, identified
}
