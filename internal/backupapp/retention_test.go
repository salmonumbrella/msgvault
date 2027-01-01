package backupapp_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.kenn.io/kit/backup"
	"go.kenn.io/msgvault/internal/backupapp"
)

func manifest(id, parent, created string, depth int) *backup.Manifest {
	m := &backup.Manifest{SnapshotID: id, ParentID: parent, CreatedAt: created}
	m.DB.MapChainDepth = depth
	return m
}

func TestRetentionSelectionKeepsChainsOfKeptSnapshots(t *testing.T) {
	// A <- B <- C is one chain, D <- E another; created in that order.
	snaps := []*backup.Manifest{
		manifest("A", "", "2026-01-01T00:00:00Z", 0),
		manifest("B", "A", "2026-01-02T00:00:00Z", 1),
		manifest("C", "B", "2026-01-03T00:00:00Z", 2),
		manifest("D", "", "2026-01-04T00:00:00Z", 0),
		manifest("E", "D", "2026-01-05T00:00:00Z", 1),
	}
	for keep, want := range map[int][]string{
		1: {"A", "B", "C"}, // E needs D
		2: {"A", "B", "C"},
		3: {}, // C needs B and A
		9: {},
	} {
		got, err := backupapp.RetentionSelection(snaps, keep)
		require.NoError(t, err)
		assert.Equal(t, want, got, "keep=%d", keep)
	}
}

func TestRetentionSelectionTreatsPortableSnapshotsAsSelfContained(t *testing.T) {
	portable := manifest("P", "A", "2026-01-02T00:00:00Z", 3)
	portable.Metadata = &backup.ManifestMetadata{Format: "x", Blob: "b"}
	got, err := backupapp.RetentionSelection([]*backup.Manifest{manifest("A", "", "2026-01-01T00:00:00Z", 0), portable}, 1)
	require.NoError(t, err)
	assert.Equal(t, []string{"A"}, got)
}

func TestRetentionSelectionRejectsBadInput(t *testing.T) {
	_, err := backupapp.RetentionSelection(nil, 0)
	require.ErrorContains(t, err, "keep must be at least 1")
	_, err = backupapp.RetentionSelection([]*backup.Manifest{manifest("B", "A", "2026-01-02T00:00:00Z", 1)}, 1)
	require.ErrorContains(t, err, `snapshot B needs missing parent "A"`)
}
