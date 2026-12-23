//go:build windows

package cmd

import (
	"testing"

	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/config"
)

func createBackupTokenSnapshot(t *testing.T, cfg *config.Config, dbPath, attachments string) *backup.Repo {
	t.Helper()
	return createSelectedTokenSnapshot(t, cfg, dbPath, attachments, selectBackupTokens(t, cfg))
}
