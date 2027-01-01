package backupcmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"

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
	var writeErr error
	if dryRun && err == nil {
		_, writeErr = fmt.Fprintf(out, "Would forget %d snapshots\n", len(result.Forgotten))
		for _, id := range result.Forgotten {
			if writeErr != nil {
				break
			}
			_, writeErr = fmt.Fprintln(out, id)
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
	if err := refuseSymlinkedPruneDirs(r); err != nil {
		return result, err
	}
	snapshots, err := r.ListSnapshots()
	if err != nil {
		return result, fmt.Errorf("listing snapshots: %w", err)
	}
	// A partial copy may contain packs whose manifests haven't arrived yet.
	if len(snapshots) == 0 {
		return result, nil
	}
	ids, err := backupapp.RetentionSelection(snapshots, keep)
	if err != nil {
		return result, err
	}
	// A preview only needs Verify's shared lock. Leave other readers alone.
	if forceUnlock && !dryRun {
		lock, err := r.AcquireExclusiveLockContext(ctx, "prune", true)
		if err != nil {
			return result, fmt.Errorf("acquiring prune lock: %w", err)
		}
		if err := lock.Release(); err != nil {
			return result, fmt.Errorf("releasing prune lock: %w", err)
		}
	}
	if len(ids) > 0 {
		if err := verifyRetainedSnapshots(ctx, r, app, ids, dryRun && forceUnlock); err != nil {
			return result, err
		}
	}
	if dryRun {
		result.Forgotten = ids
		return result, nil
	}
	if len(ids) > 0 {
		forgotten, err := backup.Forget(ctx, r, backup.ForgetOptions{SnapshotIDs: ids})
		if forgotten != nil {
			result.Forgotten = forgotten.Forgotten
		}
		if err != nil {
			return result, fmt.Errorf("forgetting snapshots: %w", err)
		}
	}
	// Always retry pack cleanup, even if a previous run already forgot the snapshots.
	pruned, err := backup.Prune(ctx, r, app, backup.PruneOptions{})
	if pruned != nil {
		result.PacksRemoved = len(pruned.RemovedPacks)
		result.BytesRemoved = pruned.BytesRemoved
	}
	if err != nil {
		return result, fmt.Errorf("pruning packs: %w", err)
	}
	return result, nil
}

// Kit's Prune refuses symlinked directories only after snapshots are forgotten.
func refuseSymlinkedPruneDirs(r *backup.Repo) error {
	for _, name := range []string{"packs", "indexes", "staging", "snapshots"} {
		path := r.Path(name)
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("checking repository directory: %w", err)
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("repository directory %s must not be a symlink", path)
		}
	}
	return nil
}

func verifyRetainedSnapshots(ctx context.Context, r *backup.Repo, app backup.App, ids []string, forceUnlock bool) error {
	verified, err := backup.Verify(ctx, r, app, backup.VerifyOptions{
		All: true, Quick: true, ForceUnlock: forceUnlock,
	})
	if err != nil {
		return fmt.Errorf("verifying snapshots: %w", err)
	}
	for _, problem := range verified.Problems {
		if !slices.Contains(ids, problem.SnapshotID) {
			return fmt.Errorf("verifying kept snapshot %s: %s", problem.SnapshotID, problem.Detail)
		}
	}
	return nil
}
