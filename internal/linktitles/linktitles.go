// Package linktitles finds web links in notes and reads their page titles.
package linktitles

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/dlclark/regexp2"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding"

	"go.kenn.io/msgvault/internal/remoteimage"
	"go.kenn.io/msgvault/internal/textutil"
)

// Adapted from linkify-it 5.0.2, lib/re.mjs and index.mjs. See third_party/linkify-it/LICENSE.
const (
	letter  = `[^<>｜\p{Z}\p{P}\p{Cc}]`
	label   = `(?:xn--[a-z0-9-]{1,59}|` + letter + `(?:(?:-|` + letter + `){0,61}` + letter + `)?)`
	port    = `(?::(?:6(?:[0-4][0-9]{3}|5(?:[0-4][0-9]{2}|5(?:[0-2][0-9]|3[0-5])))|[1-5]?[0-9]{1,4}))?`
	endHost = `(?=$|[<>｜\p{Z}\p{P}\p{Cc}])(?![-_]|:[0-9]|\.-|\.(?!$|[\p{Z}\p{P}\p{Cc}]))`
	path    = `(?:[/?#](?:[^\p{Z}\p{Cc}<>｜()\[\]{}.,"'?!;-]|` +
		`\[[^\p{Z}\p{Cc}\]]*\]|\([^\p{Z}\p{Cc})]*\)|\{[^\p{Z}\p{Cc}}]*\}|` +
		`"[^\p{Z}\p{Cc}"]+"|'[^\p{Z}\p{Cc}']+'|'(?=` + letter + `|-)|` +
		`\.{2,}[a-z0-9%/&]|\.(?![\p{Z}\p{Cc}.]|$)|-+|[,;](?![\p{Z}\p{Cc}]|$)|` +
		`!+(?![\p{Z}\p{Cc}!]|$)|\?(?![\p{Z}\p{Cc}?]|$))+|/)?`
)

var webLink = regexp2.MustCompile(`(?:^|(?<=[<>｜\p{Z}\p{P}\p{Cc}])(?<!_))(?:https?|ftp)://`+
	`(?:[^\p{Z}\p{Cc}@/\[\]()]{1,50}@)?`+label+`(?:\.`+label+`)*`+port+endHost+path, regexp2.IgnoreCase)

func Find(text string) []string {
	urls := []string{}
	seen := make(map[string]bool)
	for m, err := webLink.FindStringMatch(text); err == nil && m != nil; m, err = webLink.FindNextMatch(m) {
		url := m.String()
		if strings.EqualFold(url[:4], "http") && !seen[url] {
			urls = append(urls, url)
			seen[url] = true
		}
	}
	return urls
}

func Fetch(ctx context.Context, fetcher *remoteimage.Fetcher, urls []string) map[string]string {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	f := *fetcher
	f.Accept, f.UserAgent = "text/html", "msgvault"
	titles := make(map[string]string)
	var mu sync.Mutex
	var group sync.WaitGroup
	for _, url := range urls {
		group.Go(func() {
			if title := fetchTitle(ctx, &f, url); title != "" {
				mu.Lock()
				titles[url] = title
				mu.Unlock()
			}
		})
	}
	group.Wait()
	return titles
}

func fetchTitle(ctx context.Context, f *remoteimage.Fetcher, url string) string {
	resp, ferr := f.Open(ctx, url)
	if ferr != nil {
		return ""
	}
	defer func() { _ = resp.Body.Close() }()
	contentType := resp.Header.Get("Content-Type")
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil || mediaType != "text/html" || resp.StatusCode != http.StatusOK {
		return ""
	}
	const limit = 512 << 10
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return ""
	}
	enc, name, certain := charset.DetermineEncoding(body, contentType)
	var reader io.Reader = bytes.NewReader(body)
	if enc != encoding.Nop && (certain || name != "windows-1252" || !validUTF8(body, len(body) == limit)) {
		reader = enc.NewDecoder().Reader(reader)
	}
	z := html.NewTokenizer(reader)
	var title string
	for {
		switch z.Next() {
		case html.TextToken, html.EndTagToken, html.CommentToken, html.DoctypeToken:
			continue
		case html.ErrorToken:
			if errors.Is(z.Err(), io.EOF) {
				return title
			}
			return ""
		case html.StartTagToken, html.SelfClosingTagToken:
			token := z.Token()
			switch token.Data {
			case "body", "svg":
				return title
			case "title":
				if title == "" && z.Next() == html.TextToken {
					title = clean(string(z.Text()))
				}
			case "meta":
				var property, content string
				for _, a := range token.Attr {
					switch a.Key {
					case "property":
						property = a.Val
					case "content":
						content = a.Val
					}
				}
				if strings.EqualFold(property, "og:title") {
					if value := clean(content); value != "" {
						return value
					}
				}
			}
		}
	}
}

func validUTF8(body []byte, capped bool) bool {
	if capped {
		for n := 1; n < utf8.UTFMax && n <= len(body); n++ {
			if !utf8.FullRune(body[len(body)-n:]) {
				body = body[:len(body)-n]
				break
			}
		}
	}
	return utf8.Valid(body)
}

func clean(s string) string {
	return textutil.TruncateRunes(strings.Join(strings.Fields(textutil.SanitizeTerminal(s)), " "), 300)
}
