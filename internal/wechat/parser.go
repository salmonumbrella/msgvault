package wechat

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	xhtml "golang.org/x/net/html"
)

var errNoRows = errors.New("WeChat export file contains no readable chat messages")

const maxInputBytes = 32 << 20

type Row struct {
	Conversation     string
	Sender           string
	Body             string
	SourceID         string
	SentAt           time.Time
	Call             bool
	sourceIDExplicit bool
}

var txtLine = regexp.MustCompile(`^\s*(.*?)\s*\(([^)]*)\)\s*:\s*(.*)$`)

func ParsePath(ctx context.Context, path, timezone string) ([]Row, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("inspect WeChat export: %w", err)
	}
	if info.IsDir() {
		var rows []Row
		err := filepath.WalkDir(path, func(filePath string, entry os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				return nil
			}
			ext := strings.ToLower(filepath.Ext(entry.Name()))
			if ext != ".txt" && ext != ".html" && ext != ".htm" {
				return nil
			}
			r, err := parseFile(ctx, filePath, timezone)
			if err != nil {
				if errors.Is(err, errNoRows) {
					return nil
				}
				return err
			}
			rows = append(rows, r...)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			return nil, fmt.Errorf("WeChat export contains no TXT or HTML files")
		}
		return rows, nil
	}
	return parseFile(ctx, path, timezone)
}

func parseFile(ctx context.Context, path, timezone string) ([]Row, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) > maxInputBytes {
		return nil, fmt.Errorf("WeChat export file exceeds %d bytes", maxInputBytes)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return nil, fmt.Errorf("load timezone %q: %w", timezone, err)
	}
	b = bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf})
	conversation := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if strings.EqualFold(conversation, "index") {
		conversation = filepath.Base(filepath.Dir(path))
	}
	var rows []Row
	if ext := strings.ToLower(filepath.Ext(path)); ext == ".html" || ext == ".htm" {
		rows, err = parseHTML(b, loc, conversation)
	} else {
		rows, err = parseTXT(b, loc, conversation)
	}
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errNoRows
	}
	return rows, nil
}

func parseTXT(b []byte, loc *time.Location, conversation string) ([]Row, error) {
	s := bufio.NewScanner(bytes.NewReader(b))
	s.Buffer(make([]byte, 1024), 1<<20)
	var rows []Row
	ordinal := 0
	var pending string
	flush := func(line string) error {
		if line == "" || strings.HasPrefix(line, "#") {
			return nil
		}
		header, body := line, ""
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			header, body = line[:i], line[i+1:]
		}
		m := txtLine.FindStringSubmatch(header)
		if len(m) != 4 {
			return nil
		}
		t, err := parseTime(m[2], loc)
		if err != nil {
			return fmt.Errorf("parse timestamp %q: %w", m[2], err)
		}
		body = strings.TrimSpace(m[3])
		if continuation := strings.TrimSpace(strings.TrimPrefix(line, header)); continuation != "" {
			body += "\n" + continuation
		}
		row := Row{Conversation: conversation, Sender: strings.TrimSpace(m[1]), Body: body, SentAt: t}
		row.Call = isCallPlaceholder(row.Body)
		row.SourceID = stableID(row, ordinal)
		ordinal++
		rows = append(rows, row)
		return nil
	}
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if txtLine.MatchString(line) {
			if pending != "" {
				if err := flush(pending); err != nil {
					return nil, err
				}
			}
			pending = line
		} else if pending != "" && line != "" {
			pending += "\n" + line
		}
	}
	if pending != "" {
		if err := flush(pending); err != nil {
			return nil, err
		}
	}
	return rows, s.Err()
}

func parseHTML(b []byte, loc *time.Location, conversation string) ([]Row, error) {
	doc, err := xhtml.Parse(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	var rows []Row
	var parseErr error
	ordinal := 0
	var walk func(*xhtml.Node)
	walk = func(n *xhtml.Node) {
		if n.Type == xhtml.ElementNode && n.Data == "div" && hasClass(n, "msg") {
			sender, stamp, body := childText(n, "dspname"), childText(n, "nt-box"), childText(n, "msg-text")
			stamp = strings.TrimPrefix(stamp, sender)
			stamp = strings.TrimSpace(stamp)
			if stamp != "" && body != "" {
				if t, e := parseTime(stamp, loc); e == nil {
					msgID := attr(n, "msgid")
					row := Row{Conversation: conversation, Sender: sender, Body: body, SentAt: t, SourceID: msgID, sourceIDExplicit: msgID != ""}
					row.Call = isCallPlaceholder(row.Body)
					if row.SourceID == "" {
						row.SourceID = stableID(row, ordinal)
					}
					ordinal++
					rows = append(rows, row)
				} else if parseErr == nil {
					parseErr = fmt.Errorf("parse timestamp %q: %w", stamp, e)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	if parseErr != nil {
		return nil, parseErr
	}
	return rows, nil
}

func parseTime(raw string, loc *time.Location) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	for _, layout := range []string{time.RFC3339, "2006-01-02 15:04:05 -0700", "2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if strings.Contains(layout, "-0700") || strings.Contains(layout, "Z07") {
			if t, err := time.Parse(layout, raw); err == nil {
				return t, nil
			}
		} else if t, err := time.ParseInLocation(layout, raw, loc); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported timestamp")
}

func stableID(row Row, ordinal int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%d", row.Conversation, row.Sender, row.SentAt.Format(time.RFC3339Nano), ordinal)))
	return "row-" + hex.EncodeToString(h[:12])
}

func stableObservationID(row Row, ordinal int) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%d", row.Conversation, row.Sender, row.SentAt.Format(time.RFC3339Nano), row.Body, ordinal)))
	return "call-" + hex.EncodeToString(h[:12])
}

func isCallPlaceholder(body string) bool {
	normalized := strings.ToLower(strings.TrimSpace(body))
	if strings.HasPrefix(normalized, "[") && strings.HasSuffix(normalized, "]") {
		normalized = strings.TrimSpace(normalized[1 : len(normalized)-1])
	}
	switch normalized {
	case "video/audio call", "video call", "voice call", "视频/语音通话", "视频通话", "语音通话":
		return true
	default:
		return false
	}
}
func attr(n *xhtml.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
func hasClass(n *xhtml.Node, key string) bool {
	for _, v := range strings.Fields(attr(n, "class")) {
		if v == key {
			return true
		}
	}
	return false
}
func childText(n *xhtml.Node, key string) string {
	var result string
	var walk func(*xhtml.Node)
	walk = func(x *xhtml.Node) {
		if x.Type == xhtml.ElementNode && hasClass(x, key) {
			result = textContent(x)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(result)
}
func textContent(n *xhtml.Node) string {
	var b strings.Builder
	var walk func(*xhtml.Node)
	walk = func(x *xhtml.Node) {
		if x.Type == xhtml.TextNode {
			b.WriteString(x.Data)
		}
		for c := x.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}
