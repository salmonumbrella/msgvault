package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// WriteGvoiceTexts adds one numbered text conversation to a Voice Takeout fixture.
func WriteGvoiceTexts(tb testing.TB, dir string, count int) {
	tb.Helper()
	var html strings.Builder
	html.WriteString(`<html><body><div class="hChatLog hfeed">`)
	for i := range count {
		fmt.Fprintf(&html, `<div class="message"><abbr class="dt" title="2024-01-02T03:%02d:%02d.000Z">Jan 2</abbr>
<cite class="sender vcard"><a class="tel" href="tel:+12025550101"><span class="fn">Peer</span></a></cite>
<q>text%d</q></div>`, i/60, i%60, i)
	}
	html.WriteString("</div></body></html>")
	path := filepath.Join(dir, "Calls", "Peer - Text - 2024-01-02T03_00_00Z.html")
	require.NoError(tb, os.WriteFile(path, []byte(html.String()), 0o600))
}
