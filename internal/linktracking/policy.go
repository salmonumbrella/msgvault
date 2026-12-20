// Package linktracking selects authored outbound URLs without network access.
package linktracking

import (
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"

	"go.kenn.io/msgvault/internal/msgsegment"
)

// Span is a half-open byte range in the original message.
type Span struct {
	Start, End int
	URL        string
}

type Policy struct {
	PreserveEmbeds        bool
	SkipHosts, ShortHosts []string
}

// Embed preset v1. Match whole labels including subdomains.
const embedsV1 = `discord.com discord.gg facebook.com fb.watch messenger.com m.me instagram.com instagr.am linkedin.com lnkd.in
reddit.com redd.it snapchat.com threads.net threads.com tumblr.com x.com twitter.com t.co
groupme.com line.me lin.ee signal.me signal.group slack.com t.me telegram.me whatsapp.com wa.me viber.com weixin.qq.com wechat.com
messages.google.com chat.google.com voice.google.com youtube.com youtu.be youtube-nocookie.com tiktok.com vimeo.com open.spotify.com soundcloud.com bsky.app`

func hostName(s string) string {
	h, err := idna.Lookup.ToASCII(s)
	if err != nil {
		return ""
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}

type excluded map[string]bool

func exclusions(p Policy) excluded {
	hosts := excluded{}
	for _, h := range strings.Fields("localhost local internal lan home localdomain corp intranet private onion invalid test arpa dub.sh") {
		hosts[h] = true
	}
	if p.PreserveEmbeds {
		for _, h := range strings.Fields(embedsV1) {
			hosts[h] = true
		}
	}
	for _, group := range [][]string{p.SkipHosts, p.ShortHosts} {
		for _, h := range group {
			name := hostName(strings.TrimSpace(h))
			if name == "" {
				return nil
			}
			hosts[name] = true
		}
	}
	return hosts
}

var (
	sensitivePath = regexp.MustCompile(`(?i)(^|[^a-z0-9])(reset|invite|invitation|auth|oauth2?|login|signin|password|token|verify|magic|unsubscribe|activate|sso|authorize)([^a-z0-9]|$)`)
	publicValue   = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)
)

func (skip excluded) allows(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || strings.ContainsAny(raw, "#\\") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	if port := u.Port(); port != "" && !(u.Scheme == "https" && port == "443" || u.Scheme == "http" && port == "80") {
		return false
	}
	h := hostName(u.Hostname())
	if !strings.Contains(h, ".") || len(h) > 253 || strings.Contains(h, ":") {
		return false
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return false
	}
	for {
		label, rest, more := strings.Cut(h, ".")
		if skip[h] || len(label) == 0 || len(label) > 63 {
			return false
		}
		if !more {
			if label[0] < 'a' || label[0] > 'z' {
				return false
			}
			break
		}
		h = rest
	}
	if sensitivePath.MatchString(u.Path) || strings.ContainsAny(u.Path, "%@;\\") {
		return false
	}
	params, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return false
	}
	for key, values := range params {
		if (key != "v" && key != "t" && key != "utm_source") || len(values) != 1 || !publicValue.MatchString(values[0]) {
			return false
		}
	}
	return true
}

var (
	// Only consume complete inline destinations. Never scan a label or title as prose.
	markdown = regexp.MustCompile(`^\[[^\[\]]*\]\(\s*([^\s<>]+?)(?:\s+(?:"[^"]*"|'[^']*'))?\s*\)(?:$|[\s.,!?;:])`)
	htmlTag  = regexp.MustCompile(`(?i)</?[a-z][a-z0-9-]*(?:[\s>])`)
	mimeLine = regexp.MustCompile(`(?i)^(content-[a-z-]+|mime-version|subject|from|to|cc|bcc):`)
)

// Scan returns ordered, non-overlapping spans. Refuse to guess where history
// starts beyond the segmenter's inspection limit.
func Scan(body string, p Policy) []Span {
	parts := msgsegment.Split(body)
	skip := exclusions(p)
	if parts.Truncated || skip == nil || !utf8.ValidString(body) {
		return nil
	}
	var spans []Span
	var fence string
	for _, part := range parts.Segments {
		if part.Kind != msgsegment.Authored {
			continue
		}
		offset := part.Start
		for raw := range strings.SplitAfterSeq(body[part.Start:part.End], "\n") {
			base := offset
			offset += len(raw)
			line := strings.TrimRight(raw, "\r\n")
			trimmed := strings.TrimSpace(line)
			if fence != "" {
				if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == "" {
					fence = ""
				}
				continue
			}
			if strings.HasPrefix(trimmed, "~~~") || strings.HasPrefix(trimmed, "```") {
				fence = trimmed[:len(trimmed)-len(strings.TrimLeft(trimmed, trimmed[:1]))]
				continue
			}
			if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") || mimeLine.MatchString(trimmed) || htmlTag.MatchString(line) {
				continue
			}
			var complete bool
			spans, complete = skip.scanLine(spans, line, base)
			// An unclosed code span or link label may continue on later lines.
			if !complete {
				return spans
			}
		}
	}
	return spans
}

func (skip excluded) scanLine(spans []Span, line string, base int) ([]Span, bool) {
	for i := 0; i < len(line); {
		start, end := i, i
		switch line[i] {
		case '`':
			n := len(line[i:]) - len(strings.TrimLeft(line[i:], "`"))
			closeAt := strings.Index(line[i+n:], line[i:i+n])
			if closeAt < 0 {
				return spans, false
			}
			i += n + closeAt + n
			continue
		case '[':
			m := markdown.FindStringSubmatchIndex(line[i:])
			if m == nil {
				return spans, false
			}
			start, end = i+m[2], i+m[3]
			image := i > 0 && line[i-1] == '!'
			i += m[1]
			if image || balancedEnd(line[start:end]) != end-start {
				continue
			}
		default:
			r, size := utf8.DecodeRuneInString(line[i:])
			i += size
			if r != 'h' && r != 'H' {
				continue
			}
			prev, _ := utf8.DecodeLastRuneInString(line[:start])
			if start != 0 && !unicode.IsSpace(prev) && !strings.ContainsRune("(<'\"“‘→", prev) {
				continue
			}
			if !strings.EqualFold(line[start:min(start+8, len(line))], "https://") && !strings.EqualFold(line[start:min(start+7, len(line))], "http://") {
				continue
			}
			// Consume a whole token before trimming punctuation. A delimiter
			// inside it could otherwise hide a signed query or private suffix.
			for i < len(line) {
				r, size = utf8.DecodeRuneInString(line[i:])
				if unicode.IsSpace(r) {
					break
				}
				i += size
			}
			candidate := strings.TrimRight(line[start:i], ".,;:!?。，！？")
			switch prev {
			case '<':
				candidate = strings.TrimSuffix(candidate, ">")
			case '"':
				candidate = strings.TrimSuffix(candidate, "\"")
			case '\'':
				candidate = strings.TrimSuffix(candidate, "'")
			case '“':
				candidate = strings.TrimSuffix(candidate, "”")
			case '‘':
				candidate = strings.TrimSuffix(candidate, "’")
			}
			if strings.ContainsAny(candidate, "<>\"“”‘’。，！？") {
				continue
			}
			n := balancedEnd(candidate)
			if n <= 0 {
				continue
			}
			end = start + n
		}
		raw := line[start:end]
		if skip.allows(raw) {
			spans = append(spans, Span{Start: base + start, End: base + end, URL: raw})
		}
	}
	return spans, true
}

// balancedEnd leaves surrounding parentheses outside the destination.
// An unmatched opening or internal closing parenthesis is ambiguous.
func balancedEnd(s string) int {
	depth := 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth == 0 {
				if strings.Trim(s[i:], ")") == "" {
					return i
				}
				return -1
			}
			depth--
		}
	}
	if depth != 0 {
		return -1
	}
	return len(s)
}
