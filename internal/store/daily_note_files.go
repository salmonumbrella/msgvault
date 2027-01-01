package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"go.kenn.io/msgvault/internal/store/dbcore"
)

type DailyNoteEntryFile struct {
	ID        int64     `json:"id"`
	EntryID   int64     `json:"entry_id"`
	Filename  string    `json:"filename"`
	MIMEType  string    `json:"mime_type"`
	SizeBytes int64     `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
}

// Keep the entry alive without blocking an edit waiting for the person.
func (s *Store) lockDailyNoteEntryTx(ctx context.Context, tx *loggedTx, id int64) error {
	lock := ""
	if s.dialect.DriverName() == postgresDriverName {
		lock = " FOR KEY SHARE"
	}
	err := tx.QueryRowContext(ctx, "SELECT id FROM daily_note_entries WHERE id = ?"+lock, id).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDailyNoteEntryNotFound
	}
	return err
}

const noteFileColumns = "id, entry_id, filename, mime_type, size_bytes, created_at, content_hash"

func scanNoteFile(row scanner) (*DailyNoteEntryFile, string, error) {
	var f DailyNoteEntryFile
	var hash string
	err := row.Scan(&f.ID, &f.EntryID, &f.Filename, &f.MIMEType, &f.SizeBytes, &f.CreatedAt, &hash)
	if err != nil {
		return nil, "", err
	}
	return &f, hash, nil
}

func (s *Store) AddDailyNoteEntryFileContext(ctx context.Context, entryID int64, hash, path, name, mimeType string, size int64) (*DailyNoteEntryFile, error) {
	var file *DailyNoteEntryFile
	err := s.withTxContext(ctx, func(tx *loggedTx) error {
		if err := s.lockDailyNoteEntryTx(ctx, tx, entryID); err != nil {
			return err
		}
		var err error
		file, _, err = scanNoteFile(tx.QueryRowContext(ctx, `INSERT INTO daily_note_entry_files
			(entry_id, content_hash, storage_path, filename, mime_type, size_bytes)
			VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT (entry_id, content_hash, filename) DO UPDATE SET filename = excluded.filename
			RETURNING `+noteFileColumns, entryID, hash, path, name, mimeType, size))
		return err
	})
	return file, err
}

func (s *Store) GetDailyNoteEntryFileContext(ctx context.Context, id int64) (*DailyNoteEntryFile, string, error) {
	return scanNoteFile(s.db.QueryRowContext(ctx, "SELECT "+noteFileColumns+" FROM daily_note_entry_files WHERE id = ?", id))
}

func (s *Store) DeleteDailyNoteEntryFileContext(ctx context.Context, id int64) error {
	return s.db.QueryRowContext(ctx, "DELETE FROM daily_note_entry_files WHERE id = ? RETURNING id", id).Scan(&id)
}

func loadNoteFiles(ctx context.Context, q LoggedReader, entries []DailyNoteEntry) error {
	if len(entries) == 0 {
		return nil
	}
	byID := make(map[int64]*DailyNoteEntry, len(entries))
	args := make([]any, len(entries))
	for i := range entries {
		entry := &entries[i]
		entry.Files = []DailyNoteEntryFile{}
		byID[entry.ID] = entry
		args[i] = entry.ID
	}
	rows, err := q.QueryContext(ctx, "SELECT "+noteFileColumns+" FROM daily_note_entry_files WHERE entry_id IN ("+dbcore.Placeholders(len(args))+") ORDER BY entry_id, id", args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		f, _, err := scanNoteFile(rows)
		if err != nil {
			return err
		}
		entry := byID[f.EntryID]
		entry.Files = append(entry.Files, *f)
	}
	return rows.Err()
}
