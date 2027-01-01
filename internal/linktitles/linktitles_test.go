package linktitles_test

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"go.kenn.io/msgvault/internal/linktitles"
	"go.kenn.io/msgvault/internal/remoteimage"
	"go.kenn.io/msgvault/internal/store"
)

func TestNoteLinkCorpus(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/lib/notes/link-corpus.json")
	require.NoError(t, err)
	var corpus []struct {
		Text string   `json:"text"`
		URLs []string `json:"urls"`
	}
	require.NoError(t, json.Unmarshal(raw, &corpus))
	for _, tc := range corpus {
		assert.Equal(t, tc.URLs, linktitles.Find(store.NoteTextWithoutMentions(tc.Text)), tc.Text)
	}
}

func fakeFetcher() *remoteimage.Fetcher {
	f := remoteimage.NewFetcher()
	f.LookupNetIP = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	return f
}

func TestFetchNoteLinkTitles(t *testing.T) {
	t.Parallel()
	late := strings.Repeat(" ", 1024) + "<title>Café menu</title>"
	pages := map[string]string{
		"/utf8":  late,
		"/cut":   late + strings.Repeat(" ", (512<<10)-len(late)-1) + "—",
		"/og":    `<title>Other</title><meta content=" Garden  &amp;  plan " property="og:title">`,
		"/blank": `<meta property="og:title" content=" "><title>One&#10;two&#x202e;</title>`,
		"/long":  "<title>" + strings.Repeat("é", 301) + "</title>",
		"/limit": strings.Repeat(" ", 512<<10) + "<title>Late</title>",
		"/body":  "<body><title>Late</title>",
		"/svg":   "<svg><title>Icon</title></svg>",
		"/empty": "<head></head>",
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "text/html", r.Header.Get("Accept"))
		assert.Equal(t, "msgvault", r.UserAgent())
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/utf8", "/cut":
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, pages[r.URL.Path])
		case "/short":
			w.Header().Set("Content-Length", "2048")
			_, _ = fmt.Fprint(w, "<title>Incomplete</title>", strings.Repeat(" ", 1024))
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			zw := gzip.NewWriter(w)
			_, _ = fmt.Fprint(zw, "<title>Compressed</title>")
			assert.NoError(t, zw.Close())
		case "/legacy":
			w.Header().Set("Content-Type", "text/html; charset=windows-1252")
			_, _ = fmt.Fprint(w, "<title>Caf\xe9</title>")
		case "/image":
			w.Header().Set("Content-Type", "image/png")
			_, _ = fmt.Fprint(w, "<title>Image</title>")
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, "<title>Missing</title>")
		default:
			_, _ = fmt.Fprint(w, pages[r.URL.Path])
		}
	}))
	t.Cleanup(upstream.Close)
	f := fakeFetcher()
	f.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, network, upstream.Listener.Addr().String())
		if err != nil {
			return nil, fmt.Errorf("dial fake page: %w", err)
		}
		return conn, nil
	}
	const base = "http://example.com"
	urls := []string{base + "/gzip", base + "/legacy", base + "/image", base + "/missing", base + "/short"}
	for path := range pages {
		urls = append(urls, base+path)
	}
	assert.Equal(t, map[string]string{
		base + "/og": "Garden & plan", base + "/blank": "One two", base + "/long": strings.Repeat("é", 297) + "...",
		base + "/gzip": "Compressed", base + "/legacy": "Café",
		base + "/utf8": "Café menu", base + "/cut": "Café menu",
	}, linktitles.Fetch(t.Context(), f, urls))
}

func TestNoteLinkTitleBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := fakeFetcher()
		f.DialContext = func(context.Context, string, string) (net.Conn, error) {
			client, server := net.Pipe()
			go func() {
				defer func() { _ = server.Close() }()
				reader := bufio.NewReader(server)
				req, err := http.ReadRequest(reader)
				if !assert.NoError(t, err) {
					return
				}
				defer func() { _ = req.Body.Close() }()
				if req.URL.Path == "/slow" {
					_, _ = reader.ReadByte()
					return
				}
				_, _ = fmt.Fprint(server, "HTTP/1.1 200 OK\r\nContent-Type: text/html\r\nConnection: close\r\n\r\n<title>Fast</title>")
			}()
			return client, nil
		}
		start := time.Now()
		const fast = "http://example.com/fast"
		got := linktitles.Fetch(t.Context(), f, []string{"http://example.com/slow", fast})
		assert.Equal(t, 4*time.Second, time.Since(start))
		assert.Equal(t, map[string]string{fast: "Fast"}, got)
	})
}
