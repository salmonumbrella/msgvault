package backupapp

import (
	"errors"
	"fmt"

	"go.kenn.io/kit/backup"
)

// ValidateRetentionKeep checks the count before opening a repository or selecting snapshots.
func ValidateRetentionKeep(keep int) error {
	if keep < 1 {
		return errors.New("backup retention: keep must be at least 1")
	}
	return nil
}

// RetentionSelection takes snapshots oldest first, as returned by ListSnapshots.
// It preserves the newest keep snapshots and every page map needed to restore them.
func RetentionSelection(snapshots []*backup.Manifest, keep int) ([]string, error) {
	if err := ValidateRetentionKeep(keep); err != nil {
		return nil, err
	}
	byID := make(map[string]*backup.Manifest, len(snapshots))
	for _, m := range snapshots {
		byID[m.SnapshotID] = m
	}
	kept := make(map[string]bool)
	for _, m := range snapshots[max(0, len(snapshots)-keep):] {
		for !kept[m.SnapshotID] {
			kept[m.SnapshotID] = true
			// Portable metadata and baseline maps are self-contained.
			if m.Metadata != nil || m.DB.MapChainDepth == 0 {
				break
			}
			parent := byID[m.ParentID]
			if parent == nil {
				return nil, fmt.Errorf("backup retention: snapshot %s needs missing parent %q", m.SnapshotID, m.ParentID)
			}
			m = parent
		}
	}
	selected := make([]string, 0, len(snapshots)-len(kept))
	for _, m := range snapshots {
		if !kept[m.SnapshotID] {
			selected = append(selected, m.SnapshotID)
		}
	}
	return selected, nil
}
