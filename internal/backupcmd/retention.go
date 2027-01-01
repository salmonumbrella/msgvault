package backupcmd

import (
	"context"
	"fmt"
	"io"

	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
	"go.kenn.io/msgvault/internal/clioutput"
)

type backupRetentionResult struct {
	Forgotten    []string
	PacksRemoved int
	BytesRemoved int64
}

// RunPrune reports completed work even if a later repository operation fails.
func RunPrune(ctx context.Context, out io.Writer, r *backup.Repo, version string, keep int, dryRun, forceUnlock bool) error {
	result, err := applyBackupRetention(ctx, r, backupapp.New(version), keep, dryRun, forceUnlock)
	if dryRun {
		if err == nil {
			_, _ = fmt.Fprintf(out, "Would forget %d snapshots\n", len(result.Forgotten))
		}
	} else if err == nil || len(result.Forgotten) > 0 || result.PacksRemoved > 0 {
		_, _ = fmt.Fprintf(out, "Forgot %d snapshots; removed %d packs (%s)\n", len(result.Forgotten), result.PacksRemoved, clioutput.FormatSize(result.BytesRemoved))
	}
	return err
}

func applyBackupRetention(ctx context.Context, r *backup.Repo, app backup.App, keep int, dryRun, forceUnlock bool) (backupRetentionResult, error) {
	var result backupRetentionResult
	snapshots, err := r.ListSnapshots()
	if err != nil {
		return result, err
	}
	ids, err := backupapp.RetentionSelection(snapshots, keep)
	if err != nil {
		return result, err
	}
	if len(ids) > 0 {
		forgotten, err := backup.Forget(ctx, r, backup.ForgetOptions{SnapshotIDs: ids, DryRun: dryRun, ForceUnlock: forceUnlock})
		if forgotten != nil {
			result.Forgotten = forgotten.Forgotten
			if dryRun {
				result.Forgotten = forgotten.Selected
			}
		}
		if err != nil {
			return result, err
		}
	}
	// Prune sees only manifests on disk, so it cannot predict a dry run's savings.
	if dryRun {
		return result, nil
	}
	// Always retry pack cleanup, even if a previous run already forgot the snapshots.
	pruned, err := backup.Prune(ctx, r, app, backup.PruneOptions{ForceUnlock: forceUnlock})
	if pruned != nil {
		result.PacksRemoved = len(pruned.RemovedPacks)
		result.BytesRemoved = pruned.BytesRemoved
	}
	return result, err
}
