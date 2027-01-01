package logging

import (
	"fmt"
	"io"
	"os"
	"time"

	"go.kenn.io/kit/atomicfile"
)

// OpenServeLog writes the start banner and returns the offset of this attempt.
func OpenServeLog(path string) (*os.File, int64, error) {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("open serve log: %w", err)
	}
	// Leave room for startup errors before the child can rotate past the offset.
	if info, err := file.Stat(); err == nil && info.Size() >= maxFileBytes-1<<20 {
		if err := rotateServeLog(path, KeepRotated); err != nil {
			warnRotation(file, err)
		}
	}
	if _, err := fmt.Fprintf(file, "\n--- msgvault serve background start %s ---\n", time.Now().Format(time.RFC3339)); err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("write serve log header: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("stat serve log: %w", err)
	}
	return file, info.Size(), nil
}

// The console handler serializes writes. Direct output also grows the file.
type serveLogWriter struct {
	stderr          io.Writer
	path            string
	maxBytes, limit int64
	keep            int
}

func (w *serveLogWriter) Write(p []byte) (int, error) {
	if info, err := os.Stat(w.path); err == nil && info.Size() >= w.limit {
		w.limit = w.maxBytes
		if err := rotateServeLog(w.path, w.keep); err != nil {
			w.limit += info.Size()
			warnRotation(w.stderr, err)
		}
	}
	return w.stderr.Write(p)
}

func warnRotation(w io.Writer, err error) {
	_, _ = fmt.Fprintf(w, "warning: could not rotate serve.log: %v\n", err)
}

// Keep stdout, stderr and subprocesses on the same file. A direct write
// between the end of the copy and the truncate can be lost.
func rotateServeLog(path string, keep int) error {
	src, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = src.Close() }()
	info, err := src.Stat()
	if err != nil {
		return err
	}
	dst, err := atomicfile.Create(path+".1", atomicfile.WithPerm(0o600))
	if err != nil {
		return err
	}
	defer func() { _ = dst.Abort() }()
	if _, err = dst.ReadFrom(src); err != nil {
		return err
	}
	if err := shiftCopies(path, keep); err != nil {
		return err
	}
	if err := dst.Commit(); err != nil {
		return err
	}
	// `logs --all` sorts by this date. A wrong one must not stop the truncate.
	_ = os.Chtimes(path+".1", time.Time{}, info.ModTime())
	return os.Truncate(path, 0)
}
