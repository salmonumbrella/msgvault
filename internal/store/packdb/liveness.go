// Package packdb holds attachment liveness SQL shared by the live archive
// and unpublished restore databases.
package packdb

import (
	"context"
	"database/sql"
	"fmt"
)

const AttachmentHashesSQL = `
	SELECT LOWER(content_hash) FROM attachments
	WHERE content_hash IS NOT NULL AND content_hash != ''
	UNION
	SELECT LOWER(thumbnail_hash) FROM attachments
	WHERE thumbnail_hash IS NOT NULL AND thumbnail_hash != ''`

// ReferencedHashesSQL includes note files starting with archive schema 93.
const ReferencedHashesSQL = AttachmentHashesSQL + `
	UNION SELECT content_hash FROM daily_note_entry_files`

type RowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func HasNoteFiles(ctx context.Context, q RowQuerier) (bool, error) {
	return TableExists(ctx, q, "daily_note_entry_files", UsesPostgres(ctx, q))
}

// UsesPostgres probes PostgreSQL first. The probe succeeds
// without special privileges there; SQLite treats the unknown function as a
// statement-local error and keeps its read transaction usable.
func UsesPostgres(ctx context.Context, tx RowQuerier) bool {
	var version string
	return tx.QueryRowContext(ctx, `SELECT current_setting('server_version_num')`).Scan(&version) == nil
}

func TableExists(
	ctx context.Context,
	tx RowQuerier,
	table string,
	postgres bool,
) (bool, error) {
	query := `
		SELECT EXISTS (
			SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?
		)`
	if postgres {
		query = `
			SELECT EXISTS (
				SELECT 1 FROM information_schema.tables
				WHERE table_schema = current_schema() AND table_name = $1
			)`
	}
	var exists bool
	if err := tx.QueryRowContext(ctx, query, table).Scan(&exists); err != nil {
		return false, fmt.Errorf("inspect %s schema: %w", table, err)
	}
	return exists, nil
}
