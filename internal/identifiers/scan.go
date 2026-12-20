// Package identifiers extracts untrusted, locally observed claims from messages.
package identifiers

import (
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"go.kenn.io/msgvault/internal/emailattribution"
	"go.kenn.io/msgvault/internal/namematch"
	"go.kenn.io/msgvault/internal/sensitive"
	"go.kenn.io/msgvault/internal/textimport"
	"go.kenn.io/msgvault/internal/vector/preprocess"
	"golang.org/x/net/html"
)

// Kinds lists the public filters accepted by the HTTP and MCP APIs.
func Kinds() []string {
	return []string{"account", "iban", "bic", "routing", "sort_code", "phone", "payment_link", "reply_to", "reply_address", "domain"}
}

type Claim struct {
	Kind  string `json:"kind"`
	Value string `json:"value"`
}

var (
	numeric    = regexp.MustCompile(`(?i)\b(account|acct|routing|aba|sort[ -]?code|phone|mobile|tel|whatsapp|new number|call me|text me)(?:[ \t]+(?:number|no\.?|at))?\b[ \t]*(?:is\b)?[ \t:#.=]*(\+?\(?[0-9](?:[ ().-]*[0-9]){2,})\b`)
	bic        = regexp.MustCompile(`(?i)\b(?:swift(?:/bic)?|bic(?:/swift)?)(?: code)?[ \t:#=]+([a-z]{6}[a-z0-9]{2}(?:[a-z0-9]{3})?)\b`)
	link       = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)
	payment    = regexp.MustCompile(`(?i)\b(pay(?:ment)?(?: (?:here|link|online|now|at|via|invoice))?|checkout)[ \t:=]*$`)
	separators = strings.NewReplacer(" ", "", "-", "", "(", "", ")", "", ".", "")
	swaps      = strings.NewReplacer("rn", "m", "0", "o", "1", "l", "vv", "w")
)

func NearDomain(a, b string) bool {
	if namematch.AtMostOne(a, b) || swaps.Replace(a) == swaps.Replace(b) {
		return true
	}
	if len(a) != len(b) {
		return false
	}
	for i := 0; i+1 < len(a); i++ {
		if a[i] != b[i] {
			return a[i] == b[i+1] && a[i+1] == b[i] && a[i+2:] == b[i+2:]
		}
	}
	return false
}

func ReplyTo(raw []byte) []Claim {
	m, err := mail.ReadMessage(strings.NewReader(string(raw[:min(len(raw), emailattribution.MaxHeaderBytes)])))
	if err != nil {
		return nil
	}
	list, err := m.Header.AddressList("Reply-To")
	if err != nil {
		return nil
	}
	var claims []Claim
	for _, a := range list {
		claims = append(claims, Claim{"reply_to", strings.ToLower(a.Address)})
	}
	return claims
}

// A draft URL needs no label because it will be checked against a pending claim.
func paymentURL(raw string, labelled bool) string {
	u, err := url.Parse(strings.TrimRight(raw, ".,;)"))
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") {
		return ""
	}
	u.Host = strings.ToLower(u.Host)
	switch u.Hostname() {
	case "checkout.stripe.com":
		// Hosted checkout sessions rotate on every transaction.
		return ""
	case "paypal.me", "cash.app", "venmo.com":
		// Amounts and payment notes can vary without a change of payee.
		account, _, _ := strings.Cut(strings.Trim(u.EscapedPath(), "/"), "/")
		if account == "" {
			return ""
		}
		return u.Scheme + "://" + u.Host + "/" + account
	case "buy.stripe.com":
		u.RawQuery = ""
		u.Fragment = ""
	default:
		if !labelled {
			return ""
		}
	}
	return u.String()
}

func Scan(text, markup string) []Claim {
	var out []Claim
	seen := make(map[Claim]bool)
	add := func(k, v string) {
		c := Claim{k, v}
		if len(v) > 0 && len(v) <= 1800 && !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	addLink := func(raw, label string) { add("payment_link", paymentURL(raw, payment.MatchString(label))) }
	if markup != "" {
		visible := preprocess.MaskReplyQuotes(authoredHTML(markup))
		if strings.TrimSpace(text) == "" {
			text = visible
		}
		for _, line := range strings.Split(visible, "\n") {
			for _, p := range link.FindAllStringIndex(line, -1) {
				addLink(line[p[0]:p[1]], line[:p[0]])
			}
		}
	}
	text = preprocess.MaskReplyQuotes(text)
	for _, f := range sensitive.Scan(text) {
		if f.Kind == "iban" {
			add("iban", strings.ReplaceAll(text[f.Start:f.End], " ", ""))
		}
	}
	for _, m := range bic.FindAllStringSubmatch(text, -1) {
		add("bic", strings.ToUpper(m[1]))
	}
	for _, m := range numeric.FindAllStringSubmatch(text, -1) {
		n := separators.Replace(m[2])
		switch strings.ToLower(m[1]) {
		case "account", "acct":
			if len(n) <= 20 && !strings.HasPrefix(n, "+") {
				add("account", n)
			}
		case "routing", "aba":
			if len(n) == 9 && !strings.HasPrefix(n, "+") {
				add("routing", n)
			}
		case "sortcode", "sort code", "sort-code":
			if len(n) == 6 && !strings.HasPrefix(n, "+") {
				add("sort_code", n)
			}
		default:
			if phone, err := textimport.NormalizePhone(m[2]); err == nil {
				add("phone", phone)
			}
		}
	}
	for _, p := range link.FindAllStringIndex(text, -1) {
		addLink(text[p[0]:p[1]], text[:p[0]])
	}
	return out
}

// authoredHTML keeps link destinations next to their labels and removes quoted
// subtrees before applying plain-text reply boundaries.
func authoredHTML(markup string) string {
	root, err := html.Parse(strings.NewReader(markup))
	if err != nil {
		return ""
	}
	var b strings.Builder
	var visit func(*html.Node)
	visit = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			return
		}
		var href string
		if n.Type == html.ElementNode {
			switch n.Data {
			case "blockquote", "script", "style", "head", "template":
				return
			case "br", "div", "p", "tr", "li":
				b.WriteByte('\n')
			}
			for _, attribute := range n.Attr {
				if attribute.Key == "class" && strings.Contains(attribute.Val, "gmail_quote") {
					return
				}
				if n.Data == "a" && attribute.Key == "href" {
					href = attribute.Val
				}
			}
		}
		for child := n.FirstChild; child != nil; child = child.NextSibling {
			visit(child)
		}
		if href != "" {
			b.WriteString(": " + href + "\n")
		}
	}
	visit(root)
	return b.String()
}
