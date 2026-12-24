package cmd

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/importer"
	"go.kenn.io/msgvault/internal/store"
)

func TestImportICSCommandRequiresIdentifier(t *testing.T) {
	root := newRootCommand()
	root.AddCommand(newImportICSCommand())
	var output bytes.Buffer
	root.SetOut(&output)
	root.SetErr(&output)
	root.SetArgs([]string{"--home", t.TempDir(), "--no-log-file", "import-ics", "example.ics"})
	err := executeRootContext(t.Context(), root)
	require.ErrorContains(t, err, "--identifier is required")
	assert.Equal(t, 2, ExitCode(err))
	assert.Contains(t, output.String(), "hint:")
}

func TestImportICSCommandImportsFile(t *testing.T) {
	assertions := assert.New(t)
	requirements := require.New(t)

	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	cfg := lifecycleTestConfig(t.TempDir())
	ctx := withStoreResolverConfig(t, cfg)
	path := filepath.Join(t.TempDir(), "example.ics")
	raw := []byte("BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:command@example.com\r\nDTSTART:20270302T120000Z\r\nSUMMARY:Example command event\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n")
	requirements.NoError(os.WriteFile(path, raw, 0600))
	cmd := newImportICSCommand()
	var out bytes.Buffer
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{path, "--identifier", "example-export"})
	requirements.NoError(cmd.Execute())
	assertions.Equal("Events: 1 updated, 0 not updated\n", out.String())
	out.Reset()
	cmd = newImportICSCommand()
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{path, "--identifier", "example-export"})
	requirements.NoError(cmd.Execute())
	assertions.Equal("Events: 0 updated, 1 not updated\n", out.String())
	st, err := store.Open(cfg.DatabaseDSN())
	requirements.NoError(err)
	t.Cleanup(func() { requirements.NoError(st.Close()) })
	_, err = st.GetSourceByTypeAndIdentifier(t.Context(), "ics", "example-export")
	requirements.NoError(err)
	invalid := filepath.Join(t.TempDir(), "invalid.ics")
	requirements.NoError(os.WriteFile(invalid, []byte("invalid calendar"), 0600))
	_, err = importer.ImportICS(t.Context(), st, invalid, "invalid-export")
	requirements.Error(err)
	_, err = st.GetSourceByTypeAndIdentifier(t.Context(), "ics", "invalid-export")
	requirements.ErrorIs(err, store.ErrSourceNotFound)
	oversized := filepath.Join(t.TempDir(), "oversized.ics")
	large := "BEGIN:VCALENDAR\r\nBEGIN:VEVENT\r\nUID:large@example.com\r\nDTSTART:20270302T120000Z\r\nDESCRIPTION:" + strings.Repeat("x", 64<<20) + "\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	requirements.NoError(os.WriteFile(oversized, []byte(large), 0600))
	result, err := importer.ImportICS(t.Context(), st, oversized, "oversized-export")
	requirements.NoError(err)
	requirements.Len(result.Skipped, 1)
	requirements.ErrorContains(result.Skipped[0], "large@example.com")
	_, err = st.GetSourceByTypeAndIdentifier(t.Context(), "ics", "oversized-export")
	requirements.ErrorIs(err, store.ErrSourceNotFound)
}

func TestImportICSCommandSkipsUnreadableEvents(t *testing.T) {
	t.Setenv(daemonCLISubprocessEnv, strconv.Itoa(os.Getppid()))
	ctx := withStoreResolverConfig(t, lifecycleTestConfig(t.TempDir()))
	path := filepath.Join(t.TempDir(), "mixed.ics")
	raw := "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nPRODID:-//Example//EN\r\n" +
		"BEGIN:VEVENT\r\nUID:title@example.com\r\nDTSTAMP:20270301T120000Z\r\nDTSTART:20270302T120000Z\r\nSUMMARY:Bad\\: title\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:zone@example.com\r\nDTSTAMP:20270301T120000Z\r\nDTSTART;TZID=Customized Time Zone:20270302T090000\r\nEND:VEVENT\r\n" +
		"BEGIN:VEVENT\r\nUID:good@example.com\r\nDTSTAMP:20270301T120000Z\r\nDTSTART:20270302T120000Z\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n"
	require.NoError(t, os.WriteFile(path, []byte(raw), 0600))
	cmd := newImportICSCommand()
	var out, diagnostics bytes.Buffer
	cmd.SetContext(ctx)
	cmd.SetOut(&out)
	cmd.SetErr(&diagnostics)
	cmd.SetArgs([]string{path, "--identifier", "mixed"})
	require.ErrorContains(t, cmd.Execute(), "2 events were not imported")
	assert.Contains(t, out.String(), "Events: 1 updated, 0 not updated, 2 skipped")
	assert.Contains(t, diagnostics.String(), "title@example.com")
	assert.Contains(t, diagnostics.String(), "invalid escape sequence")
	assert.Contains(t, diagnostics.String(), "zone@example.com")
	assert.Contains(t, diagnostics.String(), "unknown time zone")
}
