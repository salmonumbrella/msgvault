package logview

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/msgvault/internal/logging"
)

func TestFollowLogFileContinuesInNewFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// The follower reads the real file at every tick of the fake clock, so
		// start it just before midnight UTC.
		time.Sleep(24*time.Hour - 10*time.Second)
		dir := t.TempDir()
		write := func(path, message string) {
			t.Helper()
			f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
			require.NoError(t, err)
			_, err = f.WriteString(`{"level":"INFO","msg":"` + message + `"}` + "\n")
			require.NoError(t, err)
			require.NoError(t, f.Close())
		}
		today := filepath.Join(dir, todaysLogName())
		write(today, "earlier")

		ctx, cancel := context.WithCancel(t.Context())
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- Follow(ctx, today, Filter{}, &out) }()
		synctest.Wait()

		// The file is full: it becomes a numbered copy.
		write(today, "last-before-full")
		require.NoError(t, os.Rename(today, today+".1"))
		write(today, "first-after-full")
		time.Sleep(time.Second)

		// Two files fill up before the next read.
		write(today, "second-file")
		require.NoError(t, os.Rename(today+".1", today+".2"))
		require.NoError(t, os.Rename(today, today+".1"))
		write(today, "third-file")
		require.NoError(t, os.Rename(today+".2", today+".3"))
		require.NoError(t, os.Rename(today+".1", today+".2"))
		require.NoError(t, os.Rename(today, today+".1"))
		write(today, "fourth-file")
		time.Sleep(2 * time.Second)

		// At midnight UTC the daemon starts a file for the new day.
		time.Sleep(10 * time.Second)
		write(today, "last-of-day")
		tomorrow := filepath.Join(dir, todaysLogName())
		require.NotEqual(t, today, tomorrow)
		write(tomorrow, "first-of-next-day")
		time.Sleep(time.Second)

		cancel()
		require.NoError(t, <-done)
		var messages []string
		for line := range bytes.Lines(out.Bytes()) {
			for field := range bytes.FieldsSeq(line) {
				if bytes.ContainsRune(field, '-') {
					messages = append(messages, string(field))
				}
			}
		}
		assert.Equal(t, []string{"last-before-full", "first-after-full", "second-file", "third-file", "fourth-file", "last-of-day", "first-of-next-day"}, messages)
	})
}

func TestFollowServeLogAfterRotation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "serve.log")
		writeFile(t, path, "earlier\n")
		file, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
		require.NoError(t, err)
		defer func() { _ = file.Close() }()
		// The daemon's writer rotates serve.log before its next record.
		result, err := logging.BuildHandler(logging.Options{
			ConsolePath: path, Stderr: file, FileDisabled: true, MaxFileBytes: 20, HumanConsole: true,
		})
		require.NoError(t, err)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var out bytes.Buffer
		done := make(chan error, 1)
		go func() { done <- Follow(ctx, path, Filter{}, &out) }()
		synctest.Wait()
		_, err = file.WriteString("unfinished line")
		require.NoError(t, err)
		time.Sleep(time.Second)
		_, err = file.WriteString(" ends\nunread line\n")
		require.NoError(t, err)
		slog.New(result.Handler).Info("after rotation")
		time.Sleep(time.Second)

		// Emptied by hand, without a copy to read first.
		_, err = file.WriteString("dropped half")
		require.NoError(t, err)
		time.Sleep(time.Second)
		require.NoError(t, os.Remove(path+".1"))
		writeFile(t, path, "by hand\n")
		time.Sleep(time.Second)
		cancel()
		require.NoError(t, <-done)
		assert.Equal(t, "unfinished line ends\nunread line\nafter rotation\nby hand\n", out.String())
	})
}
