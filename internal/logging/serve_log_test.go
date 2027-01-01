package logging

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOpenServeLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.log")
	require.NoError(t, os.WriteFile(path, []byte("old\n"), 0o600))
	file, offset, err := OpenServeLog(path)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Contains(t, string(data), "old\n\n--- msgvault serve background start ")
	assert.Equal(t, int64(len(data)), offset)

	// The copy keeps the date of its lines.
	require.NoError(t, os.Truncate(path, maxFileBytes-1<<20))
	yesterday := time.Now().AddDate(0, 0, -1)
	require.NoError(t, os.Chtimes(path, yesterday, yesterday))
	before, err := os.Stat(path)
	require.NoError(t, err)
	file, _, err = OpenServeLog(path)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	after, err := os.Stat(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, before.ModTime(), after.ModTime())

	// A directory blocks the shift into the last slot.
	require.NoError(t, os.Truncate(path, maxFileBytes))
	for i := 1; i < KeepRotated; i++ {
		require.NoError(t, os.WriteFile(fmt.Sprintf("%s.%d", path, i), []byte("older"), 0o600))
	}
	require.NoError(t, os.Mkdir(fmt.Sprintf("%s.%d", path, KeepRotated), 0o700))
	file, _, err = OpenServeLog(path)
	require.NoError(t, err)
	require.NoError(t, file.Close())
	data, err = os.ReadFile(path)
	require.NoError(t, err)
	assert.Regexp(t, `^warning: could not rotate serve\.log: .+\n\n--- msgvault serve background start `, string(data[maxFileBytes:]))
}

func TestReadOnlyServeLogKeepsCopies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.log")
	require.NoError(t, os.WriteFile(path, []byte("current"), 0o400))
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		require.NoError(t, f.Close())
		t.Skip("process can write to read-only files")
	}
	require.NoError(t, os.WriteFile(path+".1", []byte("previous"), 0o600))
	require.NoError(t, os.WriteFile(path+".2", []byte("oldest"), 0o600))
	require.Error(t, rotateServeLog(path, 2))
	for suffix, want := range map[string]string{".1": "previous", ".2": "oldest"} {
		data, err := os.ReadFile(path + suffix)
		require.NoError(t, err)
		assert.Equal(t, want, string(data), suffix)
	}
}

func TestServeLogCopyFailure(t *testing.T) {
	// A directory cannot be opened for writing.
	path := filepath.Join(t.TempDir(), "serve.log")
	require.NoError(t, os.Mkdir(path, 0o700))
	require.NoError(t, os.WriteFile(path+".1", []byte("previous"), 0o600))
	require.Error(t, rotateServeLog(path, KeepRotated))
	data, err := os.ReadFile(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, "previous", string(data))
}

func TestServeLogRetriesAfterAnotherFullLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "serve.log")
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	require.NoError(t, err)
	t.Cleanup(func() { _ = file.Close() })
	require.NoError(t, os.WriteFile(path+".1", []byte("older"), 0o600))
	require.NoError(t, os.Mkdir(path+".2", 0o700))
	// Far longer than a warning line, which also counts toward the limit.
	full := strings.Repeat("full", 250)
	w := &serveLogWriter{file, path, 1000, 1000, 2}
	_, err = w.Write([]byte(full))
	require.NoError(t, err)
	_, err = w.Write([]byte("a"))
	require.NoError(t, err)
	require.NoError(t, os.Remove(path+".2"))
	_, err = w.Write([]byte("bcd"))
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Regexp(t, "^"+full+"warning: could not rotate serve\\.log: .+\nabcd$", string(data))
	data, err = os.ReadFile(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, "older", string(data))
	_, err = w.Write([]byte(full))
	require.NoError(t, err)
	want, err := os.ReadFile(path)
	require.NoError(t, err)
	_, err = w.Write([]byte("retry"))
	require.NoError(t, err)
	data, err = os.ReadFile(path + ".1")
	require.NoError(t, err)
	assert.Equal(t, string(want), string(data))
}

func TestServeLogRotatesWhileOpen(t *testing.T) {
	if path := os.Getenv("MSGVAULT_TEST_SERVE_LOG"); path != "" {
		result, err := BuildHandler(Options{ConsolePath: path, FileDisabled: true, MaxFileBytes: 1, KeepRotated: 2})
		require.NoError(t, err)
		logger := slog.New(result.Handler)
		for _, msg := range []string{"oldest", "previous", "current"} {
			logger.Info(msg)
		}
		_, err = os.Stdout.WriteString("direct stdout\n")
		require.NoError(t, err)
		_, err = os.Stderr.WriteString("direct stderr\n")
		require.NoError(t, err)
		return
	}
	path := filepath.Join(t.TempDir(), "serve.log")
	exe, err := os.Executable()
	require.NoError(t, err)
	file, _, err := OpenServeLog(path)
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestServeLogRotatesWhileOpen$")
	cmd.Env = append(os.Environ(), "MSGVAULT_TEST_SERVE_LOG="+path)
	cmd.Stdout, cmd.Stderr = file, file
	err = cmd.Run()
	require.NoError(t, file.Close())
	require.NoError(t, err)
	assert.NoFileExists(t, path+".3")
	for suffix, want := range map[string]string{"": "current", ".1": "previous", ".2": "oldest"} {
		data, err := os.ReadFile(path + suffix)
		require.NoError(t, err)
		assert.Contains(t, string(data), "msg="+want)
		assert.Equal(t, 1, bytes.Count(data, []byte("msg=")))
		if suffix == "" {
			assert.Contains(t, string(data), "direct stdout\ndirect stderr\n")
		}
	}
}
