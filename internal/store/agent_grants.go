package store

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json/v2"
	"fmt"

	"go.kenn.io/msgvault/internal/agentgrant"
)

func (s *Store) SaveAgentGrant(ctx context.Context, row agentgrant.Record) error {
	permissions, err := json.Marshal(row.Permissions)
	if err != nil {
		return err
	}
	sources, err := json.Marshal(row.Sources)
	if err != nil {
		return err
	}
	bind := s.dialect.JSONBindExpr()
	_, err = s.db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO agent_grants
 (id,label,secret_sha256,permissions,sources,created_at,expires_at)
 VALUES (?, ?, ?, %s, %s, ?, ?)`, bind, bind), row.ID, row.Label, hex.EncodeToString(row.Digest[:]),
		string(permissions), string(sources), row.CreatedAt.UTC(), sql.NullTime{Time: row.ExpiresAt.UTC(), Valid: !row.ExpiresAt.IsZero()})
	return err
}

func (s *Store) ListAgentGrants(ctx context.Context) ([]agentgrant.Record, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,label,secret_sha256,permissions,sources,created_at,expires_at FROM agent_grants`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var grants []agentgrant.Record
	for rows.Next() {
		var row agentgrant.Record
		var digest string
		var permissions, sources []byte
		var expiry sql.NullTime
		if err := rows.Scan(&row.ID, &row.Label, &digest, &permissions, &sources, &row.CreatedAt, &expiry); err != nil {
			return nil, fmt.Errorf("scan agent grant %q: %w", row.ID, err)
		}
		if len(digest) != hex.EncodedLen(len(row.Digest)) {
			return nil, fmt.Errorf("invalid digest for grant %q", row.ID)
		}
		if _, err := hex.Decode(row.Digest[:], []byte(digest)); err != nil {
			return nil, fmt.Errorf("grant %q: %w", row.ID, err)
		}
		if err := json.Unmarshal(permissions, &row.Permissions); err != nil {
			return nil, fmt.Errorf("grant %q permissions: %w", row.ID, err)
		}
		// Ignoring a renamed sender restriction could silently widen access.
		if err := json.Unmarshal(sources, &row.Sources, json.RejectUnknownMembers(true)); err != nil {
			return nil, fmt.Errorf("grant %q sources: %w", row.ID, err)
		}
		row.CreatedAt = row.CreatedAt.UTC()
		row.ExpiresAt = expiry.Time.UTC()
		row.Persisted = true
		grants = append(grants, row)
	}
	return grants, rows.Err()
}

func (s *Store) DeleteAgentGrant(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM agent_grants WHERE id = ?", id)
	return err
}
