package wechat

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCallObservationsTXT(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Direct Chat.txt")
	content := "Peer (2026-01-02 03:04): [Video/Audio Call]\nPeer (2026-01-02 03:05): voice note\n"
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	first, err := ParseCallObservations(t.Context(), path, "UTC")
	require.NoError(t, err)
	second, err := ParseCallObservations(t.Context(), path, "UTC")
	require.NoError(t, err)
	require.Len(t, first, 1)
	require.Equal(t, first, second)
	assert.Equal(t, "Direct Chat", first[0].Conversation)
	assert.Equal(t, "Peer", first[0].Sender)
	assert.Equal(t, "[Video/Audio Call]", first[0].Placeholder)
	assert.Equal(t, "2026-01-02T03:04:00Z", first[0].SentAt.UTC().Format(observationTimeFormat))
	assert.Equal(t, first[0].SourceID, second[0].SourceID)
}

func TestParseCallObservationsHTMLKeepsMessageID(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "Group.html")
	html := `<html><body><div class="msg chat left" msgid="call-42"><div class="nt-box"><span class="dspname">Peer</span> 2026-01-02 03:04:05 +0000</div><span class="msg-text"><pre>视频/语音通话</pre></span></div></body></html>`
	require.NoError(t, os.WriteFile(path, []byte(html), 0o600))

	observations, err := ParseCallObservations(t.Context(), path, "UTC")
	require.NoError(t, err)
	require.Len(t, observations, 1)
	assert.Equal(t, "Group", observations[0].Conversation)
	assert.Equal(t, "call-42", observations[0].SourceID)
	assert.Equal(t, "视频/语音通话", observations[0].Placeholder)
}

func TestParseCallObservationsDirectoryUsesSessionDirectory(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "Synthetic Group")
	require.NoError(t, os.MkdirAll(session, 0o700))
	html := `<div class="msg chat left" msgid="call-dir"><div class="nt-box"><span class="dspname">Peer</span> 2026-01-02 03:04:05 +0000</div><span class="msg-text">[Video/Audio Call]</span></div>`
	require.NoError(t, os.WriteFile(filepath.Join(session, "index.html"), []byte(html), 0o600))

	observations, err := ParseCallObservations(t.Context(), dir, "UTC")
	require.NoError(t, err)
	require.Len(t, observations, 1)
	assert.Equal(t, "Synthetic Group", observations[0].Conversation)
}

func TestParseCallObservationsRejectsMalformedTimestamp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "broken.txt")
	require.NoError(t, os.WriteFile(path, []byte("Peer (not-a-time): [Voice Call]\n"), 0o600))

	_, err := ParseCallObservations(t.Context(), path, "UTC")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported timestamp")
}

const observationTimeFormat = "2006-01-02T15:04:05Z07:00"
