package fileutil

import (
	"context"
	"io"
)

// ContextReader checks cancellation before each read. It cannot interrupt
// a read already blocked in the underlying reader.
type ContextReader struct {
	Context context.Context
	Reader  io.Reader
}

func (r *ContextReader) Read(p []byte) (int, error) {
	if err := r.Context.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}
