package backupapp

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.kenn.io/kit/backup"
)

// RetentionSelection returns forgettable snapshot IDs oldest first, preserving
// the newest keep snapshots and every page map needed to restore them.
func RetentionSelection(snapshots []*backup.Manifest, keep int) ([]string, error) {
	if keep < 1 {
		return nil, errors.New("backup retention: keep must be at least 1")
	}
	ordered := slices.Clone(snapshots)
	slices.SortFunc(ordered, func(a, b *backup.Manifest) int {
		return strings.Compare(a.CreatedAt, b.CreatedAt)
	})
	byID := make(map[string]*backup.Manifest, len(ordered))
	for _, m := range ordered {
		byID[m.SnapshotID] = m
	}
	kept := make(map[string]bool)
	for _, m := range ordered[max(0, len(ordered)-keep):] {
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
	selected := make([]string, 0, len(ordered)-len(kept))
	for _, m := range ordered {
		if !kept[m.SnapshotID] {
			selected = append(selected, m.SnapshotID)
		}
	}
	return selected, nil
}
