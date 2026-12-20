package linktracking

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLinkTrackingPolicy(t *testing.T) {
	require.Equal(t, []Span{{Start: 3, End: 20, URL: "https://a.example"}}, Scan("→https://a.example.", Policy{}))
	p := Policy{PreserveEmbeds: true, SkipHosts: []string{"Private.Example.org.", "bücher.example"}, ShortHosts: []string{"sho.rt"}}
	const hosts = `discord.com discord.gg facebook.com fb.watch messenger.com m.me instagram.com instagr.am linkedin.com lnkd.in
reddit.com redd.it snapchat.com threads.net threads.com tumblr.com x.com twitter.com t.co
groupme.com line.me lin.ee signal.me signal.group slack.com t.me telegram.me whatsapp.com wa.me viber.com weixin.qq.com wechat.com
messages.google.com chat.google.com voice.google.com youtube.com youtu.be youtube-nocookie.com tiktok.com vimeo.com open.spotify.com soundcloud.com bsky.app`
	for _, h := range strings.Fields(hosts) {
		u := "https://Sub." + strings.ToUpper(h) + "./watch?v=abc"
		assert.Empty(t, Scan(u, p), u)
		assert.Len(t, Scan(u, Policy{}), 1, u)
	}
	p.PreserveEmbeds = false
	for _, s := range []string{
		"https://user:password@site.example", "https://user%40mail.example@site.example", "https://site.example%40other.example",
		"https://127.0.0.1", "https://[::1]", "https://[2001:db8::1]", "http://localhost", "http://printer.local", "https://db.internal", "https://host.home.arpa",
		"http://bad..example", "https://-bad.example", "https://site.example:8443", "https://sub.private.example.org", "https://xn--bcher-kva.example", "https://sho.rt/key", "https://dub.sh/key",
		"https://site.example/Reset-password/key", "https://site.example/%69nvite/key", "https://site.example/oauth/accept",
		"https://site.example/?X-Amz-Signature=key", "https://site.example/?v=abc&%74oken=key", "https://site.example/?unknown=value", "https://site.example/#access_token=key",
		"> https://quoted.example", "-- \nhttps://signature.example", "---------- Forwarded message ---------\nhttps://old.example",
		"`https://code.example`", "```go\nhttps://code.example\n```", "~~~\nhttps://code.example\n~~~",
		"`code\nhttps://code.example\n`", "<a href=\"https://attribute.example\">text</a>",
		"[label](https://site.example/a(b), next)", "[label](https://site.example/a(b)",
		"https://site.example/a(b)?sig=hidden", "https://site.example/a，?sig=hidden",
		"https://site.example。internal/path", "https://site.example/%61uth?id=x",
		"![image](https://file.example/image)", "[broken](https://broken.example", "Content-Location: https://attachment.example",
	} {
		assert.Empty(t, Scan(s, p), s)
	}
	body := "'https://quoted.example/a(b)', [text](https://host.example/a(b)), next “https://x.com.example.org/a(b(c))”， [https://label.example](https://dest.example/a(b) \"see https://title.example\")\n> https://quoted.example\n\nHTTPS://例え.example/?t=5&utm_source=blog! https://dest.example/a(b)"
	spans := Scan(body, Policy{PreserveEmbeds: true})
	var got []string
	end := 0
	for _, s := range spans {
		require.GreaterOrEqual(t, s.Start, end)
		require.Equal(t, s.URL, body[s.Start:s.End])
		got = append(got, s.URL)
		end = s.End
	}
	assert.Equal(t, []string{"https://quoted.example/a(b)", "https://host.example/a(b)", "https://x.com.example.org/a(b(c))", "https://dest.example/a(b)", "HTTPS://例え.example/?t=5&utm_source=blog", "https://dest.example/a(b)"}, got)
}

func TestLinkTrackingAuthoredBoundaries(t *testing.T) {
	for _, body := range []string{
		"List-Unsubscribe: <https://mail.example/remove/abc>",
		"Content-Location:\n https://file.example/path",
		"``code ``` https://code.example/path ``",
		"- ```<code>\n  https://code.example/path\n  ```",
		"1. ~~~<code>\n   https://code.example/path\n   ~~~",
		"https://0x7f.0x1/path",
	} {
		assert.Empty(t, Scan(body, Policy{}), body)
	}
	assert.Equal(t, []Span{{Start: 10, End: 27, URL: "https://a.example"}}, Scan("[FYI] see https://a.example", Policy{}))
	const dest = "https://a.example/foo(bar),baz"
	assert.Equal(t, []Span{{Start: 4, End: 4 + len(dest), URL: dest}}, Scan("[x]("+dest+" \"see https://title.example/secret here\")", Policy{}))
}

func TestLinkTrackingMarkdownReferences(t *testing.T) {
	for _, body := range []string{
		"![photo][img]\n\n[img]: https://files.example/photo",
		"![photo][img]\n\n[img]:\n  https://files.example/photo",
		"[see][doc]\n\n[doc]: https://files.example/doc\n  \"see https://title.example here\"",
		"[doc]:\nhttps://files.example/doc\n'see https://title.example here'",
	} {
		assert.Empty(t, Scan(body, Policy{}), body)
	}
	const dest = "https://dest.example"
	const prefix = `[see \] https://label.example here](`
	assert.Equal(t, []Span{{Start: len(prefix), End: len(prefix) + len(dest), URL: dest}}, Scan(prefix+dest+")", Policy{}))
}
