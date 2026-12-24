package importer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/klauspost/compress/zstd"
	"go.kenn.io/msgvault/internal/maildir"
	"go.kenn.io/msgvault/internal/store"
)

// MaildirImportOptions configures a read-only Maildir archive import.
// CheckpointInterval defaults to 200 and MaxMessageBytes to 128 MiB.
type MaildirImportOptions = EMLImportOptions

// MaildirImportSummary reports Maildir import progress and recoverable errors.
type MaildirImportSummary = EMLImportSummary

// ImportMaildir archives delivered Maildir messages. Content hashes make
// filename/flag renames idempotent; duplicate copies accumulate archive labels.
// Import a stable snapshot rather than a mailbox being modified concurrently.
func ImportMaildir(ctx context.Context, st *store.Store, root string, opts MaildirImportOptions) (*MaildirImportSummary, error) {
	if opts.Identifier == "" {
		return nil, errors.New("identifier is required")
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	// Confinement also protects against files replaced with external symlinks
	// between discovery and read.
	dir, err := os.OpenRoot(absRoot)
	if err != nil {
		return nil, fmt.Errorf("open Maildir root: %w", err)
	}
	defer func() { _ = dir.Close() }()
	return importRawDirectory(ctx, st, absRoot, opts, rawDirectoryLayout{
		sourceType: "maildir",
		discover: func(root string) ([]directoryMailbox, error) {
			boxes, err := maildir.Discover(root)
			result := make([]directoryMailbox, len(boxes))
			for i, box := range boxes {
				result[i] = directoryMailbox(box)
			}
			return result, err
		},
		labels: maildir.Flags,
		read: func(path string, maxBytes int64) ([]byte, error) {
			rel, err := filepath.Rel(absRoot, path)
			if err != nil {
				return nil, err
			}
			info, err := dir.Lstat(rel)
			if err != nil {
				return nil, err
			}
			if !info.Mode().IsRegular() {
				return nil, errors.New("maildir message is not a regular file")
			}
			file, err := dir.Open(rel)
			if err != nil {
				return nil, err
			}
			defer func() { _ = file.Close() }()
			opened, err := file.Stat()
			if err != nil {
				return nil, err
			}
			if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
				return nil, errors.New("maildir message changed during import")
			}
			return readMaildirMessage(bufio.NewReader(file), maxBytes)
		},
	})
}

func readMaildirMessage(r *bufio.Reader, maxBytes int64) ([]byte, error) {
	// Dovecot keeps ordinary Maildir filenames for compressed messages.
	header, err := r.Peek(4)
	if err != nil && err != io.EOF {
		return nil, fmt.Errorf("read Maildir message header: %w", err)
	}
	switch {
	case bytes.HasPrefix(header, []byte("\x1f\x8b")):
		gz, err := gzip.NewReader(r)
		if err != nil {
			return nil, fmt.Errorf("open gzip message: %w", err)
		}
		defer func() { _ = gz.Close() }()
		raw, err := readLimitedMessage(gz, maxBytes)
		if err != nil {
			return nil, fmt.Errorf("read gzip message: %w", err)
		}
		return raw, nil
	case string(header) == "\x28\xb5\x2f\xfd":
		zr, err := zstd.NewReader(r, zstd.WithDecoderConcurrency(1),
			zstd.WithDecoderMaxMemory(uint64(defaultMaxEMLMessageBytes)))
		if err != nil {
			return nil, fmt.Errorf("open zstd message: %w", err)
		}
		defer zr.Close()
		raw, err := readLimitedMessage(zr, maxBytes)
		if err != nil {
			return nil, fmt.Errorf("read zstd message: %w", err)
		}
		return raw, nil
	default:
		return readLimitedMessage(r, maxBytes)
	}
}
