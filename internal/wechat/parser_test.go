package wechat

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseTXT(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Synthetic Chat.txt")
	require.NoError(t, os.WriteFile(path, []byte("\ufeffMe (2026-01-02 03:04:05 +0000): hello\nPeer (2026-01-02 04:04): 你好\nPeer (2026-01-02 04:05): [Video/Audio Call]\n"), 0o600))
	rows, err := ParsePath(context.Background(), path, "UTC")
	require.NoError(t, err)
	require.Len(t, rows, 3)
	assert.Equal(t, "Synthetic Chat", rows[0].Conversation)
	assert.Equal(t, "Me", rows[0].Sender)
	assert.Equal(t, "hello", rows[0].Body)
	assert.Equal(t, "2026-01-02T03:04:05Z", rows[0].SentAt.UTC().Format("2006-01-02T15:04:05Z07:00"))
	assert.NotEmpty(t, rows[0].SourceID)
}

func TestParseHTML(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "group.html")
	html := `<html><body><div class="msg chat left" msgid="42"><div class="nt-box"><span class="dspname">Peer</span> 2026-01-02 03:04:05 +0000</div><span class="msg-text"><pre>Hello &amp; goodbye</pre></span></div></body></html>`
	require.NoError(t, os.WriteFile(path, []byte(html), 0o600))
	rows, err := ParsePath(context.Background(), path, "UTC")
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "42", rows[0].SourceID)
	assert.Equal(t, "Hello & goodbye", rows[0].Body)
}
