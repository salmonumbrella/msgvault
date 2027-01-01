package backupcmd

import (
	"context"
	"errors"
	"fmt"
	"io"

	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
	"go.kenn.io/msgvault/internal/clioutput"
)

type backupRetentionResult struct {
	Forgotten    []string
	Tags         map[string]string
	PacksRemoved int
	BytesRemoved int64
}

// RunPrune reports completed work even if a later repository operation fails.
func RunPrune(ctx context.Context, out io.Writer, r *backup.Repo, version string, keep int, dryRun, forceUnlock bool) error {
	result, err := applyBackupRetention(ctx, r, backupapp.New(version), keep, dryRun, forceUnlock)
	var writeErr error
	if dryRun && err == nil {
		_, writeErr = fmt.Fprintf(out, "Would forget %d snapshots\n", len(result.Forgotten))
		for _, id := range result.Forgotten {
			if writeErr != nil {
				break
			}
			if tag := result.Tags[id]; tag != "" {
				_, writeErr = fmt.Fprintln(out, id, tag)
			} else {
				_, writeErr = fmt.Fprintln(out, id)
			}
		}
	} else if !dryRun && (err == nil || len(result.Forgotten) > 0 || result.PacksRemoved > 0) {
		_, writeErr = fmt.Fprintf(out, "Forgot %d snapshots; removed %d packs (%s)\n", len(result.Forgotten), result.PacksRemoved, clioutput.FormatSize(result.BytesRemoved))
	}
	if writeErr != nil {
		return errors.Join(err, fmt.Errorf("write backup prune output: %w", writeErr))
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
		result.Tags = make(map[string]string, len(ids))
		for _, id := range ids {
			result.Tags[id] = ""
		}
		for _, m := range snapshots {
			if _, forget := result.Tags[m.SnapshotID]; forget {
				result.Tags[m.SnapshotID] = m.Options.Tag
				continue
			}
			verified, err := backup.Verify(ctx, r, app, backup.VerifyOptions{
				SnapshotID: m.SnapshotID, Quick: true, ForceUnlock: forceUnlock,
			})
			// Only break the initial lock. Later locks may belong to a new operation.
			forceUnlock = false
			if err != nil {
				return result, fmt.Errorf("verifying kept snapshot %s: %w", m.SnapshotID, err)
			}
			if len(verified.Problems) > 0 {
				return result, fmt.Errorf("verifying kept snapshot %s: %s", m.SnapshotID, verified.Problems[0].Detail)
			}
		}
		forgotten, err := backup.Forget(ctx, r, backup.ForgetOptions{SnapshotIDs: ids, DryRun: dryRun})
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
